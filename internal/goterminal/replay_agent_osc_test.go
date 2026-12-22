package goterminal

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/SurTeam/Water/internal/govt"
)

func TestReplayScrollbackEvictionPreservesAgentOSC(t *testing.T) {
	term := &Terminal{size: goprotocol.TerminalSize{Columns: 80, Lines: 5}, scrollbackLines: 10}
	// Emit OSC 9;4 and OSC 7501 split across chunks before flooding scrollback.
	publishReplay(term, "\x1b]9;4;3;50\x07\x1b]7501;state=wor")
	publishReplay(term, "king:app=pi:msg=QUJD\x1b\\\n")
	for i := 0; i < 40; i++ {
		publishReplay(term, fmt.Sprintf("line-%02d\n", i))
	}

	replay := term.Replay()
	if len(replay) == 0 {
		t.Fatal("expected non-empty replay")
	}
	// Replay must not mutate stored replay[0].Data in place.
	if bytes.Contains(term.replay[0].Data, []byte("7501;")) {
		t.Fatal("Replay() mutated stored t.replay[0].Data")
	}

	emu := govt.New(80, 5, 100)
	defer emu.Close()
	for _, ev := range replay {
		if ev.Kind == goprotocol.OutputEvent {
			emu.WriteReplay(ev.Data)
		}
	}
	if p, ok := emu.ProgressState(); !ok || p != 3 {
		t.Fatalf("progress=(%d,%v), want (3,true)", p, ok)
	}
	if s, a, ok := emu.ProgramStatus(); !ok || s != "working" || a != "pi" {
		t.Fatalf("program=(%q,%q,%v), want (working,pi,true)", s, a, ok)
	}

	// A newer clear inside retained replay must override evicted OSC state.
	publishReplay(term, "\x1b]7501;state=clear\x07\n")
	emu2 := govt.New(80, 5, 100)
	defer emu2.Close()
	for _, ev := range term.Replay() {
		if ev.Kind == goprotocol.OutputEvent {
			emu2.WriteReplay(ev.Data)
		}
	}
	if _, _, ok := emu2.ProgramStatus(); ok {
		t.Fatal("retained state=clear did not override evicted program status")
	}
	if p, ok := emu2.ProgressState(); ok && p != 0 {
		t.Fatalf("retained state=clear left progress=%d", p)
	}
}

func TestReplayScrollbackEvictionRISAndInvalidRecords(t *testing.T) {
	var osc replayAgentOSC
	osc.observeBytes([]byte("\x1b]9;4;3\x07\x1b]7501;state=working:app=pi\x07"))
	// Invalid records must not overwrite valid state.
	osc.observeBytes([]byte("\x1b]7501;state=done:kind=permission\x07\x1b]7501;?\x07\x1b]7501;state=bogus\x07\x1b]9;4;9\x07"))
	if got := osc.prefix(); got != "\x1b]9;4;3\x1b\\\x1b]7501;state=working:app=pi\x1b\\" {
		t.Fatalf("after invalid records prefix=%q", got)
	}
	// RIS withdraws progress to 0 and clears program status.
	osc.observeBytes([]byte("\x1bc"))
	if got := osc.prefix(); got != "\x1b]9;4;0\x1b\\" {
		t.Fatalf("after RIS prefix=%q", got)
	}
	// state=clear discards both.
	osc.observeBytes([]byte("\x1b]7501;state=working:app=pi\x07\x1b]7501;state=clear\x07"))
	if got := osc.prefix(); got != "" {
		t.Fatalf("after clear prefix=%q", got)
	}
}

func TestCapEscapeBytesPreservesAgentOSCAcrossRedrawFlood(t *testing.T) {
	term := &Terminal{size: goprotocol.TerminalSize{Columns: 80, Lines: 24}, scrollbackLines: 20}
	publishReplay(term, "\x1b[?1049h\x1b[?1000h\x1b]9;4;3\x07\x1b]7501;state=working:app=pi\x1b\\")
	publishReplay(term, strings.Repeat("\x1b[Hframe", 100000))
	if len(term.altReplay) > screenReplayLimit(80, 24) {
		t.Fatalf("alt replay exceeded limit: %d", len(term.altReplay))
	}
	emu := govt.New(80, 24, 100)
	defer emu.Close()
	for _, ev := range term.Replay() {
		if ev.Kind == goprotocol.OutputEvent {
			emu.WriteReplay(ev.Data)
		}
	}
	if p, ok := emu.ProgressState(); !ok || p != 3 {
		t.Fatalf("alt flood progress=(%d,%v), want (3,true)", p, ok)
	}
	if s, a, ok := emu.ProgramStatus(); !ok || s != "working" || a != "pi" {
		t.Fatalf("alt flood program=(%q,%q,%v), want (working,pi,true)", s, a, ok)
	}
	if !emu.Mouse(govt.MouseEvent{Col: 5, Row: 3, Button: govt.MouseWheel, Action: govt.MouseUp}) {
		t.Fatal("alt flood lost mouse tracking mode")
	}

	// Primary redraw flood preserves OSC as well.
	primary := &Terminal{size: goprotocol.TerminalSize{Columns: 80, Lines: 24}, scrollbackLines: 20}
	publishReplay(primary, "\x1b]9;4;2\x07\x1b]7501;state=error:app=codex\x07"+strings.Repeat("\x1b[H\x1b[2J", 80000))
	emu2 := govt.New(80, 24, 100)
	defer emu2.Close()
	for _, ev := range primary.Replay() {
		if ev.Kind == goprotocol.OutputEvent {
			emu2.WriteReplay(ev.Data)
		}
	}
	if p, ok := emu2.ProgressState(); !ok || p != 2 {
		t.Fatalf("primary flood progress=(%d,%v), want (2,true)", p, ok)
	}
	if s, a, ok := emu2.ProgramStatus(); !ok || s != "error" || a != "codex" {
		t.Fatalf("primary flood program=(%q,%q,%v), want (error,codex,true)", s, a, ok)
	}

	// Tiny limit falls back to mouse prefix when mouse+OSC exceeds limit.
	stream := []byte("\x1b[?1000h\x1b]7501;state=working:app=pi\x1b\\" + strings.Repeat("a", 50))
	got := capEscapeBytes(stream, 12)
	if len(got) > 12 {
		t.Fatalf("len(got)=%d > limit 12", len(got))
	}
	if !bytes.Contains(got, []byte("\x1b[?1000h")) {
		t.Fatalf("mouse prefix dropped under tight limit: %q", got)
	}
}
