package goui

import (
	"strings"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goclient"
	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/SurTeam/Water/internal/govt"
	"github.com/google/uuid"
)

// A program that writes one frame as several syscalls can pause mid-frame.
// PTY batching flushes the prefix as its own event; an idle terminal must
// coalesce that burst for one publication window so the first snapshot drawn
// is the complete frame instead of the truncated prefix.
func TestIdleOutputCoalescesSplitFrameBeforeFirstSnapshot(t *testing.T) {
	id := uuid.New()
	emu := govt.New(40, 4, 100)
	defer emu.Close()
	term := &terminalClient{id: id, emu: emu}
	events := make(chan goclient.TerminalPush, 8)
	invalidated := make(chan struct{}, 8)
	c := &WorkspaceClient{
		session:      &goclient.Session{Events: events},
		terminals:    map[uuid.UUID]*terminalClient{id: term},
		snapshotWake: make(chan struct{}, 1),
		invalidate:   func() { invalidated <- struct{}{} },
	}
	window := &EbitengineWindow{frameWake: invalidated}
	window.frameIntervalNanos.Store(int64(time.Second / 30))
	c.native.Store(window)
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
	push := func(seq uint64, text string) {
		events <- goclient.TerminalPush{TerminalID: id, Event: goprotocol.TerminalEvent{Seq: seq, Kind: goprotocol.OutputEvent, Data: []byte(text)}}
	}
	rowText := func() string {
		term.mu.RLock()
		defer term.mu.RUnlock()
		var text strings.Builder
		for _, cell := range term.snapshot.RowsData[0].Cells {
			text.WriteString(cell.Text)
		}
		return strings.TrimRight(text.String(), " ")
	}
	push(1, "\r\x1b[2KStart")
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(200 * time.Microsecond)
	defer poll.Stop()
	for {
		term.mu.RLock()
		parsed := term.lastSeq == 1
		term.mu.RUnlock()
		if parsed {
			break
		}
		select {
		case <-poll.C:
		case <-deadline.C:
			t.Fatal("prefix was not parsed")
		}
	}
	// The writer pauses briefly inside the idle coalescing window, then
	// completes the frame in a second event.
	time.Sleep(2 * time.Millisecond)
	push(2, "ing MCP servers")
	select {
	case <-invalidated:
	case <-time.After(time.Second):
		t.Fatal("split frame was not published")
	}
	if got := rowText(); got != "Starting MCP servers" {
		t.Fatalf("first snapshot showed truncated frame %q", got)
	}
}

func TestBulkOutputSkipsIdleCoalesceDelay(t *testing.T) {
	id := uuid.New()
	emu := govt.New(40, 4, 100)
	defer emu.Close()
	term := &terminalClient{id: id, emu: emu}
	events := make(chan goclient.TerminalPush, 8)
	invalidated := make(chan struct{}, 8)
	c := &WorkspaceClient{
		session:      &goclient.Session{Events: events},
		terminals:    map[uuid.UUID]*terminalClient{id: term},
		snapshotWake: make(chan struct{}, 1),
		invalidate:   func() { invalidated <- struct{}{} },
	}
	window := &EbitengineWindow{frameWake: invalidated}
	window.frameIntervalNanos.Store(int64(time.Second / 30))
	c.native.Store(window)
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
	payload := strings.Repeat("x", idleCoalesceMaxBytes)
	events <- goclient.TerminalPush{TerminalID: id, Event: goprotocol.TerminalEvent{Seq: 1, Kind: goprotocol.OutputEvent, Data: []byte(payload)}}
	select {
	case <-invalidated:
	case <-time.After(20 * time.Millisecond):
		t.Fatal("bulk output waited for idle coalescing or full period")
	}
}
