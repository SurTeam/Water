package goserver

import (
	"net"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goagent"
	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/google/uuid"
)

type nopConn struct{ net.Conn }

func (nopConn) Close() error { return nil }

// Exhaustively verify session registration/release, guiDraining admission gate,
// webActive interaction, WaitForGUIRelease wakeups, and terminal replacement vs
// exit generation safety.
func TestShutdownStateMachineProof(t *testing.T) {
	// 1. Exhaustive releaseSession decision table across all 2^6 = 64 states.
	cases := 0
	for _, registered := range []bool{false, true} {
		for _, otherExists := range []bool{false, true} {
			for _, shutdownIfLast := range []bool{false, true} {
				for _, webActive := range []bool{false, true} {
					for _, browser := range []bool{false, true} {
						for _, focused := range []bool{false, true} {
							cases++
							s := New("")
							s.webActive.Store(webActive)
							ss := &session{id: uuid.New(), conn: nopConn{}, browser: browser}
							other := &session{id: uuid.New(), conn: nopConn{}}
							if registered {
								if !s.addSession(ss) {
									t.Fatal("addSession failed before draining")
								}
							}
							if otherExists {
								if !s.addSession(other) {
									t.Fatal("addSession(other) failed before draining")
								}
							}
							if focused && registered {
								s.sessionsMu.Lock()
								s.focusedSession = ss
								s.sessionsMu.Unlock()
							}
							// Non-browser, non-TUI count must reflect exact GUI sessions.
							wantUI := 0
							if registered && !browser {
								wantUI++
							}
							if otherExists {
								wantUI++
							}
							if got := s.uiSessionCount(); got != wantUI {
								t.Fatalf("uiSessionCount=%d want %d", got, wantUI)
							}
							// Browser sessions never pass shutdownIfLast=true at dispatch.
							effectiveFlag := shutdownIfLast && !browser
							gotShutdown := s.releaseSession(ss, effectiveFlag)
							wantShutdown := registered && effectiveFlag && !otherExists && !webActive
							if gotShutdown != wantShutdown {
								t.Fatalf("reg=%v other=%v flag=%v web=%v browser=%v: shutdown=%v want %v",
									registered, otherExists, shutdownIfLast, webActive, browser, gotShutdown, wantShutdown)
							}
							// Focused session must never point at the released session.
							s.sessionsMu.RLock()
							danglingFocus := s.focusedSession == ss
							draining := s.guiDraining
							s.sessionsMu.RUnlock()
							if danglingFocus {
								t.Fatal("focusedSession still points to released session")
							}
							if draining != wantShutdown {
								t.Fatalf("guiDraining=%v want %v", draining, wantShutdown)
							}
							// Once draining, addSession must refuse new windows.
							extra := &session{id: uuid.New(), conn: nopConn{}}
							if added := s.addSession(extra); added == draining {
								t.Fatalf("addSession=%v while draining=%v", added, draining)
							}
							_ = s.Close()
						}
					}
				}
			}
		}
	}

	// 2. WaitForGUIRelease blocks until both sessions and webActive clear, then
	// latches guiDraining=true; closing s.closing also unblocks it cleanly.
	for _, releaseBy := range []string{"drop_session", "web_stop", "server_close"} {
		s := New("")
		a, b := net.Pipe()
		ss := &session{id: uuid.New(), conn: a}
		switch releaseBy {
		case "drop_session":
			s.addSession(ss)
		case "web_stop":
			s.webActive.Store(true)
		case "server_close":
			s.addSession(ss)
			s.webActive.Store(true)
		}
		done := make(chan struct{})
		go func() {
			s.WaitForGUIRelease()
			close(done)
		}()
		select {
		case <-done:
			t.Fatalf("%s: WaitForGUIRelease returned prematurely", releaseBy)
		case <-time.After(15 * time.Millisecond):
		}
		switch releaseBy {
		case "drop_session":
			s.dropSession(ss)
		case "web_stop":
			s.webActive.Store(false)
			s.notifySessionsChanged()
		case "server_close":
			_ = s.Close()
		}
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatalf("%s: WaitForGUIRelease deadlocked", releaseBy)
		}
		if releaseBy != "server_close" && s.addSession(&session{id: uuid.New()}) {
			t.Fatalf("%s: addSession succeeded after WaitForGUIRelease", releaseBy)
		}
		_ = s.Close()
		_ = a.Close()
		_ = b.Close()
	}

	// 3. Terminal replacement-vs-exit generation safety: a retired terminal
	// (removed from registry) delivering a late ExitEvent must NEVER mutate or
	// auto-close the pane that now owns its successor.
	for _, hasAgent := range []bool{false, true} {
		s := New("")
		wid := s.model.CreateWorkspace("w")
		_, paneID, err := s.model.CreateTab(wid, "t", false)
		if err != nil {
			t.Fatal(err)
		}
		retiredTerm, err := s.registry.SpawnWithDir("/bin/sh", []string{"-c", "true"}, goprotocol.TerminalSize{Columns: 80, Lines: 24}, "/tmp")
		if err != nil {
			t.Fatal(err)
		}
		successorTerm, err := s.registry.SpawnWithDir("/bin/sh", []string{"-c", "sleep 5"}, goprotocol.TerminalSize{Columns: 80, Lines: 24}, "/tmp")
		if err != nil {
			t.Fatal(err)
		}
		var agent *goagent.DetectedAgent
		if hasAgent {
			agent = &goagent.DetectedAgent{Kind: goagent.Codex}
		}
		retiredMeta := gomodel.TerminalMeta{TerminalID: retiredTerm.ID, SessionID: uuid.New(), Program: "/bin/sh", Agent: agent}
		successorMeta := gomodel.TerminalMeta{TerminalID: successorTerm.ID, SessionID: uuid.New(), Program: "/bin/sh", Agent: agent}
		if err := s.model.InstallTerminal(paneID, retiredMeta); err != nil {
			t.Fatal(err)
		}
		// Replace transaction: install successor, then remove retired from registry.
		if err := s.model.InstallTerminal(paneID, successorMeta); err != nil {
			t.Fatal(err)
		}
		s.registry.Remove(retiredTerm.ID)

		revBefore := s.model.Revision()
		code := int32(0)
		exited := s.handleTerminalLifecycleEvent(retiredTerm, paneID, retiredMeta, goprotocol.TerminalEvent{Kind: goprotocol.ExitEvent, Seq: 9, Code: &code})
		if !exited {
			t.Fatal("retired ExitEvent did not stop watcher")
		}
		if s.model.Revision() != revBefore {
			t.Fatal("retired ExitEvent mutated model")
		}
		if got, ok := s.model.TerminalForPane(paneID); !ok || got != successorTerm.ID {
			t.Fatalf("retired ExitEvent disturbed successor: got=%s ok=%v want %s", got, ok, successorTerm.ID)
		}
		// Now deliver live ExitEvent for the active successor: must auto-close pane.
		if !s.handleTerminalLifecycleEvent(successorTerm, paneID, successorMeta, goprotocol.TerminalEvent{Kind: goprotocol.ExitEvent, Seq: 10, Code: &code}) {
			t.Fatal("live ExitEvent did not stop watcher")
		}
		if _, ok := s.model.TerminalForPane(paneID); ok {
			t.Fatal("live ExitEvent did not auto-close pane")
		}
		_ = s.Close()
	}
	t.Logf("shutdown states=%d", cases)
}
