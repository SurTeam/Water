package goagent

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Exhaustively verify profile override delta storage, retired-builtin dormancy,
// deterministic priority + ID tie-breaking across all input permutations,
// runtime metadata rule stripping, and validation boundaries.
func TestAgentProfilesProof(t *testing.T) {
	// 1. Builtin delta storage & Remove restoration across every builtin.
	for _, base := range Builtins() {
		var cfg Config
		// Putting an unmodified builtin must store zero overrides.
		cfg.Put(base)
		if len(cfg.Overrides) != 0 {
			t.Fatalf("unmodified builtin %s stored override: %+v", base.ID, cfg.Overrides)
		}
		// Modifying one field must leave unrelated override pointers nil.
		edited := base
		edited.Name = base.Name + " Custom"
		edited.Enabled = false
		cfg.Put(edited)
		if len(cfg.Overrides) != 1 || cfg.Overrides[0].Rules != nil || cfg.Overrides[0].OSC != nil || cfg.Overrides[0].Priority != nil {
			t.Fatalf("builtin %s override leaked untouched fields: %+v", base.ID, cfg.Overrides)
		}
		cfg.Remove(base.ID)
		if !reflect.DeepEqual(Profiles(cfg), Builtins()) {
			t.Fatalf("Remove(%s) did not restore exact Builtins()", base.ID)
		}
	}

	// 2. All 9 retired builtins remain dormant across Compile/Detect/Diagnose,
	// survive active builtin edits + JSON ParseConfig round-trip, reject
	// duplicates, and are removable.
	retired := []Kind{GeminiCLI, Aider, CursorAgent, Amp, Crush, Goose, QwenCode, Droid, Grok}
	for _, id := range retired {
		input := []byte(`{"overrides":[{"id":"` + string(id) + `","name":"Retired","enabled":false,"priority":17,"color":"#123456","rules":[{"all":[{"field":"name","op":"exact","value":"codex"}]}],"scrollback_on_clear_screen":false,"status_source":"process","osc":["Idle","Running","Error","Paused","Completed"],"interrupt":"sigint","exit":"ctrl-d","long_run_seconds":42}]}`)
		cfg, err := ParseConfig(input)
		if err != nil {
			t.Fatalf("retired %s ParseConfig failed: %v", id, err)
		}
		if !reflect.DeepEqual(Profiles(cfg), Builtins()) {
			t.Fatalf("retired %s leaked into Profiles()", id)
		}
		reg, err := Compile(cfg)
		if err != nil {
			t.Fatalf("retired %s Compile failed: %v", id, err)
		}
		if got := reg.Detect(Process{Name: "codex"}); got == nil || got.Kind != Codex {
			t.Fatalf("retired %s affected codex detection: %#v", id, got)
		}
		if got := reg.Detect(Process{Name: string(id)}); got != nil {
			t.Fatalf("retired %s matched itself: %#v", id, got)
		}
		edited := Builtins()[0]
		edited.Name = "Edited Claude"
		cfg.Put(edited)
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		rt, err := ParseConfig(raw)
		if err != nil || !reflect.DeepEqual(cfg, rt) {
			t.Fatalf("retired %s round-trip failed: err=%v", id, err)
		}
		if _, err := Compile(Config{Overrides: []Override{cfg.Overrides[0], cfg.Overrides[0]}}); err == nil {
			t.Fatalf("duplicate retired %s accepted", id)
		}
		cfg.Remove(id)
		for _, o := range cfg.Overrides {
			if o.ID == id {
				t.Fatalf("retired %s not removed", id)
			}
		}
	}

	// 3. Exhaustive priority + lexicographic ID tie-breaking across all 6 input
	// permutations x 2^3 enabled masks x priority triples in {-1, 0, 1}.
	// Use fixed valid UUIDv4 strings in known lexical order: id0 < id1 < id2.
	customIDs := []Kind{
		"11111111-1111-4111-8111-111111111111",
		"22222222-2222-4222-8222-222222222222",
		"33333333-3333-4333-8333-333333333333",
	}
	perms := [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	priorities := []int{-1, 0, 1}
	proc := Process{Name: "my-tool", PID: 123, PGID: 123, Started: "t0"}
	tieCases := 0
	for _, p0 := range priorities {
		for _, p1 := range priorities {
			for _, p2 := range priorities {
				prios := [3]int{p0, p1, p2}
				for enMask := 0; enMask < 8; enMask++ {
					// Compute canonical winner: highest priority, tie broken by smallest ID.
					var want Kind
					bestPrio := -1 << 30
					for i := 0; i < 3; i++ {
						if enMask&(1<<i) == 0 {
							continue
						}
						if want == "" || prios[i] > bestPrio || (prios[i] == bestPrio && customIDs[i] < want) {
							want = customIDs[i]
							bestPrio = prios[i]
						}
					}
					for _, perm := range perms {
						tieCases++
						var custom []Profile
						for _, idx := range perm {
							custom = append(custom, Profile{
								ID:        customIDs[idx],
								Name:      "Agent",
								Enabled:   enMask&(1<<idx) != 0,
								Priority:  prios[idx],
								Interrupt: "ctrl-c",
								Exit:      "sigterm",
								Rules:     []Rule{{All: []Condition{{Field: "executable", Op: "exact", Value: "my-tool"}}}},
							})
						}
						reg, err := Compile(Config{Custom: custom})
						if err != nil {
							t.Fatal(err)
						}
						diag := reg.Diagnose(proc)
						det := reg.Detect(proc)
						if want == "" {
							if diag.Selected != nil || det != nil {
								t.Fatalf("expected nil match, got diag=%+v det=%+v", diag.Selected, det)
							}
							continue
						}
						if diag.Selected == nil || diag.Selected.ID != want || len(diag.Selected.Rules) == 0 {
							t.Fatalf("Diagnose winner=%+v want %s", diag.Selected, want)
						}
						if det == nil || det.Kind != want || len(det.Profile.Rules) != 0 || det.Run.PID != 123 {
							t.Fatalf("Detect mismatch: %+v want %s (rules omitted)", det, want)
						}
					}
				}
			}
		}
	}

	// 4. Exhaustive validation rejection boundaries.
	base := Builtins()[0]
	base.ID = Kind(uuid.NewString())
	invalids := []func(*Profile){
		func(p *Profile) { p.ID = "my-agent" },
		func(p *Profile) { p.ID = "00000000-0000-1000-8000-000000000001" },
		func(p *Profile) { p.Name = "" },
		func(p *Profile) { p.Name = "   " },
		func(p *Profile) { p.Name = "bad\x00name" },
		func(p *Profile) { p.Name = strings.Repeat("a", 129) },
		func(p *Profile) { p.Priority = -10001 },
		func(p *Profile) { p.Priority = 10001 },
		func(p *Profile) { p.LongRunSeconds = -1 },
		func(p *Profile) { p.LongRunSeconds = 86401 },
		func(p *Profile) { p.Color = "#zzzzzz" },
		func(p *Profile) { p.Color = "123456" },
		func(p *Profile) { p.OSCApp = "bad app" },
		func(p *Profile) { p.OSCApp = "bad:app" },
		func(p *Profile) { p.OSCApp = strings.Repeat("a", 33) },
		func(p *Profile) { p.Interrupt = "script" },
		func(p *Profile) { p.Exit = "kill-shell" },
		func(p *Profile) { p.StatusSource = "magic" },
		func(p *Profile) { p.OSC = []string{"Waiting"} },
		func(p *Profile) { p.OSC = []string{"Idle", "Running", "Error", "Paused", "Bogus"} },
		func(p *Profile) { p.Rules = make([]Rule, 65) },
		func(p *Profile) { p.Rules = []Rule{{}} },
		func(p *Profile) { p.Rules = []Rule{{All: make([]Condition, 9)}} },
		func(p *Profile) { p.Rules = []Rule{{All: []Condition{{Field: "unknown", Op: "exact", Value: "x"}}}} },
		func(p *Profile) { p.Rules = []Rule{{All: []Condition{{Field: "name", Op: "regex", Value: "x"}}}} },
		func(p *Profile) { p.Rules = []Rule{{All: []Condition{{Field: "name", Op: "exact", Value: ""}}}} },
		func(p *Profile) { p.Rules = []Rule{{All: []Condition{{Field: "name", Op: "exact", Value: strings.Repeat("x", 513)}}}} },
		func(p *Profile) { p.Rules = []Rule{{All: []Condition{{Field: "path", Op: "glob", Value: "["}}}} },
	}
	for i, mutate := range invalids {
		p := base
		mutate(&p)
		if _, err := Compile(Config{Custom: []Profile{p}}); err == nil {
			t.Fatalf("invalid mutation %d accepted: %+v", i, p)
		}
	}
	if _, err := Compile(Config{Custom: []Profile{base, base}}); err == nil {
		t.Fatal("duplicate custom ID accepted")
	}
	if _, err := Compile(Config{Overrides: []Override{{ID: "missing"}}}); err == nil {
		t.Fatal("unknown builtin override accepted")
	}
	// Verify builtin runtime metadata omits recognition rules while preserving profile metadata.
	defReg, err := Compile(Config{})
	if err != nil {
		t.Fatal(err)
	}
	codexProc := Process{Name: "codex", PID: 123, PGID: 123, Started: "known run"}
	if got := defReg.Detect(codexProc); got == nil || len(got.Profile.Rules) != 0 || got.Profile.Name != "Codex" || got.Profile.Interrupt != "ctrl-c" || got.Run.PID != 123 {
		t.Fatalf("builtin runtime metadata=%#v", got)
	}
	if len(defReg.Diagnose(codexProc).Selected.Rules) == 0 {
		t.Fatal("builtin diagnostics lost recognition rules")
	}
	t.Logf("tieCases=%d invalidMutations=%d", tieCases, len(invalids))
}
