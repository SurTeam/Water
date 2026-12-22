package goui

import (
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goclient"
	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/SurTeam/Water/internal/govt"
	"github.com/google/uuid"
)

func TestEchoBypassPublishesAheadOfWindowAndSignals(t *testing.T) {
	id := uuid.New()
	emu := govt.New(20, 4, 100)
	defer emu.Close()
	term := &terminalClient{id: id, emu: emu, echoSignal: make(chan struct{}, 1)}
	events := make(chan goclient.TerminalPush, 8)
	invalidated := make(chan struct{}, 8)
	c := &WorkspaceClient{
		session:      &goclient.Session{Events: events},
		terminals:    map[uuid.UUID]*terminalClient{id: term},
		snapshotWake: make(chan struct{}, 1),
		invalidate:   func() { invalidated <- struct{}{} },
	}
	c.native.Store(&EbitengineWindow{frameWake: invalidated})
	done := make(chan struct{})
	go func() { c.Run(); close(done) }()
	defer func() {
		close(events)
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("worker did not exit")
		}
	}()
	awaitView := func(message string) {
		t.Helper()
		select {
		case <-invalidated:
		case <-time.After(time.Second):
			t.Fatal(message)
		}
	}
	push := func(seq uint64, text string) {
		events <- goclient.TerminalPush{TerminalID: id, Event: goprotocol.TerminalEvent{Seq: seq, Kind: goprotocol.OutputEvent, Data: []byte(text)}}
	}
	// A first burst coalesces for one publication window before publishing.
	push(1, "a")
	awaitView("first output was not published")
	// A second output without input must wait for the display to consume the
	// first view and for the publication window.
	push(2, "b")
	select {
	case <-invalidated:
		t.Fatal("non-echo output bypassed the window")
	case <-time.After(5 * time.Millisecond):
	}
	// Input into a quiet terminal marks the next output as the echo: it must
	// publish immediately, even though the window has not elapsed and the
	// first view is unacked.
	term.noteInputEcho(time.Now())
	push(3, "c")
	awaitView("echo was not published ahead of the window")
	select {
	case <-term.echoSignal:
	case <-time.After(time.Second):
		t.Fatal("echo publish did not signal the bounded wait")
	}
	term.mu.RLock()
	text := term.snapshot.RowsData[0].Cells[2].Text
	term.mu.RUnlock()
	if text != "c" {
		t.Fatalf("echo snapshot missing latest output: %q", text)
	}
	if term.echoBypass(time.Now()) {
		t.Fatal("echo credit was not consumed")
	}
}

func TestPublicationPublishesAllPendingTerminalsInOneBatch(t *testing.T) {
	wake := make(chan struct{}, 8)
	c := &WorkspaceClient{terminals: map[uuid.UUID]*terminalClient{}}
	c.native.Store(&EbitengineWindow{frameWake: wake})
	pending := make(map[*terminalClient]bool)
	texts := []string{"a", "b", "c", "d"}
	terms := make([]*terminalClient, 0, len(texts))
	for _, text := range texts {
		id := uuid.New()
		emu := govt.New(20, 4, 100)
		defer emu.Close()
		term := &terminalClient{id: id, emu: emu, echoSignal: make(chan struct{}, 1)}
		c.mu.Lock()
		c.terminals[id] = term
		c.mu.Unlock()
		c.applyTerminalEventDeferred(goclient.TerminalPush{TerminalID: id, Event: goprotocol.TerminalEvent{Seq: 1, Kind: goprotocol.OutputEvent, Data: []byte(text)}})
		pending[term] = true
		terms = append(terms, term)
	}
	if !c.publishTerminalSnapshots(pending) {
		t.Fatal("batch did not publish")
	}
	select {
	case <-wake:
	default:
		t.Fatal("batch did not request a frame")
	}
	select {
	case <-wake:
		t.Fatal("batch requested more than one frame")
	default:
	}
	for i, term := range terms {
		term.mu.RLock()
		got := term.snapshot.RowsData[0].Cells[0].Text
		term.mu.RUnlock()
		if got != texts[i] {
			t.Fatalf("terminal %d snapshot %q, want %q", i, got, texts[i])
		}
	}
}
