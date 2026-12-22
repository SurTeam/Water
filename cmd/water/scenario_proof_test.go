package main

import (
	"errors"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/google/uuid"
)

// Exercise the observation predicate on actual model dumps. Before
// removal the target can be running or marked exited. Afterwards it is
// absent. A repeated identical poll stutters in the same abstract state.
func TestScenarioProof(t *testing.T) {
	m := gomodel.New()
	var ids []uuid.UUID
	for w := 0; w < 2; w++ {
		wid := m.CreateWorkspace("")
		for j := 0; j < 2; j++ {
			_, a, err := m.CreateTab(wid, "", false)
			if err != nil {
				t.Fatal(err)
			}
			b, err := m.SplitPane(a, "right")
			if err != nil {
				t.Fatal(err)
			}
			c, err := m.SplitPane(b, "down")
			if err != nil {
				t.Fatal(err)
			}
			for _, pane := range []uuid.UUID{a, b, c} {
				id := uuid.New()
				if err := m.InstallTerminal(pane, gomodel.TerminalMeta{TerminalID: id}); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, id)
			}
		}
	}
	for i, id := range ids {
		for _, key := range ids {
			found, err := scenarioHasTerminal(m.Dump(), key)
			_, want := m.PaneForTerminal(key)
			if err != nil || found != want {
				t.Fatalf("removal %d, terminal %s: found=%v want=%v err=%v", i, key, found, want, err)
			}
		}
		running := m.Dump()
		m.SetTerminalExit(id, nil)
		exited := m.Dump()
		if !m.AutoCloseExitedTerminal(id) {
			t.Fatal("missing target")
		}
		removed := m.Dump()
		if i == 0 {
			checkSchedules(t, id, []gomodel.StateDump{running, exited, removed})
		}
		for j, state := range []gomodel.StateDump{running, exited, removed} {
			found, err := scenarioHasTerminal(state, id)
			if err != nil || found != (j != 2) {
				t.Fatalf("target %d state %d found=%v err=%v", i, j, found, err)
			}
		}
	}
}

func checkSchedules(t *testing.T, id uuid.UUID, states []gomodel.StateDump) {
	failure := errors.New("RPC failed")
	// A permanently attached terminal must not allow a successful return.
	polls := 0
	stuck := func(method string, params, out any, remaining time.Duration) error {
		if method == "state.dump" {
			polls++
			if polls > 10 {
				t.Fatal("unbounded retry")
			}
			*out.(*gomodel.StateDump) = states[1]
		}
		return nil
	}
	if err := waitScenarioExit(stuck, id, 15); err == nil {
		t.Fatal("accepted attached terminal")
	}
	// All strictly advancing subsequences ending in removal, including a
	// first dump already past removal. Inject failure at each RPC boundary.
	for mask := 0; mask < 4; mask++ {
		var trace []gomodel.StateDump
		for i, state := range states {
			if i == 2 || mask&(1<<i) != 0 {
				trace = append(trace, state)
			}
		}
		for fail := -1; fail <= len(trace); fail++ {
			step := 0
			budget := time.Second
			call := func(method string, params, out any, remaining time.Duration) error {
				if remaining <= 0 || remaining > budget {
					t.Fatal("wait budget reset")
				}
				budget = remaining
				i := step
				step++
				if i == 0 {
					if method != "terminal.wait_exit" || params.(map[string]any)["terminal_id"] != id {
						t.Fatal("wrong exit request")
					}
				} else {
					if method != "state.dump" || i > len(trace) {
						t.Fatal("unexpected poll")
					}
					*out.(*gomodel.StateDump) = trace[i-1]
				}
				if i == fail {
					return failure
				}
				return nil
			}
			err := waitScenarioExit(call, id, 1000)
			if fail < 0 && (err != nil || step != len(trace)+1) || fail >= 0 && (err != failure || step != fail+1) {
				t.Fatalf("mask=%d fail=%d steps=%d err=%v", mask, fail, step, err)
			}
		}
	}
}
