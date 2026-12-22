package goui

import (
	"bytes"
	"github.com/SurTeam/Water/internal/govt"
	"testing"
)

func TestRecoveryInputModesRestoreApplicationWheel(t *testing.T) {
	before := govt.New(80, 24, 100)
	defer before.Close()
	before.WriteReplay([]byte("\x1b[?1049h\x1b[?1003;1006h"))
	modes := recoveryInputModes(before.FrameSnapshot())
	after := govt.New(80, 24, 100)
	defer after.Close()
	after.WriteReplay([]byte(modes))
	if !after.Mouse(govt.MouseEvent{Col: 5, Row: 3, Button: govt.MouseWheel, Action: govt.MouseUp}) {
		t.Fatal("recovered application wheel fell through to scrollback")
	}
	if got := string(bytes.Join(after.TakeResponses(), nil)); got != "\x1b[<64;5;3M" {
		t.Fatalf("wheel report=%q", got)
	}
	after.WriteReplay([]byte("\x1b[?1000l"))
	if after.Mouse(govt.MouseEvent{Col: 5, Row: 3, Button: govt.MouseWheel, Action: govt.MouseUp}) {
		t.Fatal("retained application reset did not override recovery")
	}
}

func TestRecoveryAgentOSCRoundTripAndOverride(t *testing.T) {
	cases := []struct {
		name         string
		stream       string
		wantNil      bool
		wantProgress int
		wantHasProg  bool
		wantState    string
		wantApp      string
		wantHasState bool
	}{
		{"empty", "", true, 0, false, "", "", false},
		{"osc7501_with_app", "\x1b]7501;state=working:app=pi\x07", false, 0, false, "working", "pi", true},
		{"osc7501_without_app", "\x1b]7501;state=blocked:kind=permission\x1b\\", false, 0, false, "blocked", "", true},
		{"osc9_4", "\x1b]9;4;3;42\x07", false, 3, true, "", "", false},
		{"both", "\x1b]9;4;4\x07\x1b]7501;state=done:app=antigravity\x1b\\", false, 4, true, "done", "antigravity", true},
		{"cleared", "\x1b]9;4;3\x07\x1b]7501;state=working:app=pi\x07\x1b]7501;state=clear\x07", true, 0, false, "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := govt.New(80, 24, 100)
			defer before.Close()
			before.WriteReplay([]byte(tc.stream))
			got := recoveryAgentOSC(before)
			if tc.wantNil {
				if got != nil {
					t.Fatalf("got %+v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatal("got nil AgentOSC")
			}
			after := govt.New(80, 24, 100)
			defer after.Close()
			after.WriteReplay([]byte(got.Sequence()))
			prog, hasProg := after.ProgressState()
			state, app, hasState := after.ProgramStatus()
			if hasProg != tc.wantHasProg || (hasProg && prog != tc.wantProgress) {
				t.Fatalf("progress=(%d,%v), want (%d,%v)", prog, hasProg, tc.wantProgress, tc.wantHasProg)
			}
			if hasState != tc.wantHasState || state != tc.wantState || app != tc.wantApp {
				t.Fatalf("program=(%q,%q,%v), want (%q,%q,%v)", state, app, hasState, tc.wantState, tc.wantApp, tc.wantHasState)
			}
			// Newer clear / RIS in retained output overrides seeded state.
			after.WriteReplay([]byte("\x1b]7501;state=clear\x07"))
			if _, _, ok := after.ProgramStatus(); ok {
				t.Fatal("state=clear did not override recovered program status")
			}
			if prog, ok := after.ProgressState(); ok && prog != 0 {
				t.Fatalf("state=clear left progress=%d", prog)
			}
		})
	}

	// ResetAgentStatus clears checkpointed metadata.
	emu := govt.New(80, 24, 100)
	defer emu.Close()
	emu.WriteReplay([]byte("\x1b]9;4;3\x07\x1b]7501;state=working:app=pi\x07"))
	emu.ResetAgentStatus()
	if got := recoveryAgentOSC(emu); got != nil {
		t.Fatalf("after ResetAgentStatus got %+v, want nil", got)
	}

	// RIS resets recovered program status and withdraws progress to 0.
	after := govt.New(80, 24, 100)
	defer after.Close()
	after.WriteReplay([]byte("\x1b]9;4;3\x1b\\\x1b]7501;state=working:app=pi\x1b\\"))
	after.WriteReplay([]byte("\x1bc"))
	if _, _, ok := after.ProgramStatus(); ok {
		t.Fatal("RIS did not clear recovered program status")
	}
	if prog, ok := after.ProgressState(); !ok || prog != 0 {
		t.Fatalf("RIS progress=(%d,%v), want (0,true)", prog, ok)
	}
}
