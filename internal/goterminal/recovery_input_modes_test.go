package goterminal

import (
	"github.com/SurTeam/Water/internal/gosupervisor"
	"github.com/SurTeam/Water/internal/govt"
	"testing"
)

func TestLegacyRecoveryInputModes(t *testing.T) {
	modes := "\x1b[?1049h\x1b[?1003h\x1b[?1006h"
	for _, tc := range []struct {
		name    string
		attach  gosupervisor.Attach
		resumed bool
		input   string
		want    bool
	}{
		{"legacy", gosupervisor.Attach{Truncated: true}, true, modes, true},
		{"modern_empty_checkpoint", gosupervisor.Attach{Truncated: true, RestoreSupported: true}, true, modes, false},
		{"checkpoint_present", gosupervisor.Attach{Truncated: true, Restore: []byte("\x1b[?1000l")}, true, modes, false},
		{"complete_replay", gosupervisor.Attach{}, true, modes, false},
		{"new_process", gosupervisor.Attach{Truncated: true}, false, modes, false},
		{"arbitrary_output", gosupervisor.Attach{Truncated: true}, true, "hello", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seed := legacyRecoveryInputModes(tc.attach, tc.resumed, tc.input)
			if (seed != "") != tc.want {
				t.Fatalf("seed=%q want enabled=%v", seed, tc.want)
			}
			emu := govt.New(80, 24, 100)
			defer emu.Close()
			emu.WriteReplay([]byte(seed))
			ev := govt.MouseEvent{Col: 5, Row: 3, Button: govt.MouseWheel, Action: govt.MouseUp}
			if emu.Mouse(ev) != tc.want {
				t.Fatal("wheel acceptance differs from fallback guard")
			}
			emu.WriteReplay([]byte("\x1b[?1000l"))
			if emu.Mouse(ev) {
				t.Fatal("retained reset did not override fallback")
			}
		})
	}
}

func TestRecoveryAgentOSCSeed(t *testing.T) {
	osc7501 := "\x1b]7501;state=working:app=pi\x1b\\"
	osc7501NoApp := "\x1b]7501;state=blocked\x1b\\"
	osc94 := "\x1b]9;4;3\x1b\\"
	both := osc94 + osc7501

	for _, tc := range []struct {
		name    string
		resumed bool
		input   string
		want    string
	}{
		{"resumed_7501_app", true, osc7501, osc7501},
		{"resumed_7501_no_app", true, osc7501NoApp, osc7501NoApp},
		{"resumed_9_4", true, osc94, osc94},
		{"resumed_both", true, both, both},
		{"fresh_process", false, both, ""},
		{"arbitrary_text", true, "hello", ""},
		{"non_agent_osc", true, "\x1b]0;title\x1b\\", ""},
		{"bel_terminated", true, "\x1b]9;4;3\x07", ""},
		{"clear_rejected", true, "\x1b]7501;state=clear\x1b\\", ""},
		{"extra_msg_rejected", true, "\x1b]7501;state=working:msg=AAAA\x1b\\", ""},
		{"duplicate_9_4_rejected", true, osc94 + osc94, ""},
		{"trailing_junk_rejected", true, osc94 + "x", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := recoveryAgentOSCSeed(tc.resumed, tc.input); got != tc.want {
				t.Fatalf("seed=%q want %q", got, tc.want)
			}
		})
	}

	emu := govt.New(80, 24, 100)
	defer emu.Close()
	emu.WriteReplay([]byte(recoveryAgentOSCSeed(true, both)))
	if p, ok := emu.ProgressState(); !ok || p != 3 {
		t.Fatalf("progress=(%d,%v), want (3,true)", p, ok)
	}
	if s, a, ok := emu.ProgramStatus(); !ok || s != "working" || a != "pi" {
		t.Fatalf("program=(%q,%q,%v), want (working,pi,true)", s, a, ok)
	}
	// Newer status overrides seeded checkpoint.
	emu.WriteReplay([]byte("\x1b]7501;state=done:app=pi\x07"))
	if s, a, ok := emu.ProgramStatus(); !ok || s != "done" || a != "pi" {
		t.Fatalf("override program=(%q,%q,%v), want (done,pi,true)", s, a, ok)
	}
	// Clear overrides both.
	emu.WriteReplay([]byte("\x1b]7501;state=clear\x07"))
	if _, _, ok := emu.ProgramStatus(); ok {
		t.Fatal("state=clear did not clear program status")
	}
	if p, ok := emu.ProgressState(); ok && p != 0 {
		t.Fatalf("state=clear left progress=%d", p)
	}
}
