package gomodel

import (
	"math"
	"reflect"
	"testing"

	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/google/uuid"
)

// Exhaustively verify ExportLayout -> Validate -> RecoveryModel -> AdoptRecovery
// round-trip invariants across empty, single/multi-workspace, multi-tab, and
// split-tree topologies, plus negative validation of every structural violation.
func TestRecoveryLayoutRoundTripProof(t *testing.T) {
	roundTrips := 0
	for wsCount := 0; wsCount <= 2; wsCount++ {
		for tabCount := 0; tabCount <= 2; tabCount++ {
			if wsCount == 0 && tabCount > 0 {
				continue
			}
			for splitDepth := 0; splitDepth <= 2; splitDepth++ {
				if tabCount == 0 && splitDepth > 0 {
					continue
				}
				for _, withTerminal := range []bool{false, true} {
					if tabCount == 0 && withTerminal {
						continue
					}
					roundTrips++
					m := New()
					for w := 0; w < wsCount; w++ {
						wid := m.CreateWorkspace("")
						_ = m.SetWorkspaceDefaultCWD(wid, "/tmp")
						for tb := 0; tb < tabCount; tb++ {
							tid, root, err := m.CreateTab(wid, "", tb%2 == 1)
							if err != nil {
								t.Fatal(err)
							}
							panes := []uuid.UUID{root}
							if splitDepth >= 1 {
								p2, err := m.SplitPane(root, "right")
								if err != nil {
									t.Fatal(err)
								}
								_ = m.ResizePane(root, 0.35)
								panes = append(panes, p2)
							}
							if splitDepth >= 2 {
								p3, err := m.SplitPane(panes[len(panes)-1], "down")
								if err != nil {
									t.Fatal(err)
								}
								_ = m.ResizePane(panes[len(panes)-1], 0.72)
								panes = append(panes, p3)
							}
							for i, pid := range panes {
								if withTerminal && i%2 == 0 {
									label := "agent-x"
									var labelPtr *string
									if i == 0 {
										labelPtr = &label
									}
									if err := m.InstallTerminal(pid, TerminalMeta{
										TerminalID: uuid.New(),
										SessionID:  uuid.New(),
										Program:    "/bin/sh",
										CWD:        "/tmp",
										Size:       goprotocol.TerminalSize{Columns: 90, Lines: 30},
										AgentLabel: labelPtr,
									}); err != nil {
										t.Fatal(err)
									}
								}
							}
							_ = tid
						}
					}

					exported := m.ExportLayout("src-instance")
					if err := exported.Validate(); err != nil {
						t.Fatalf("exported layout failed Validate: %v", err)
					}
					prepared, panes, err := RecoveryModel(exported)
					if err != nil {
						t.Fatalf("RecoveryModel failed: %v", err)
					}
					// Simulate server restoring terminals onto prepared model.
					for _, rp := range panes {
						if !rp.Node.Terminal {
							continue
						}
						if err := prepared.InstallTerminal(rp.ID, TerminalMeta{
							TerminalID: uuid.New(),
							SessionID:  uuid.New(),
							Program:    "/bin/sh",
							CWD:        rp.Node.CWD,
							Size:       rp.Node.Size,
							AgentLabel: rp.Node.AgentLabel,
						}); err != nil {
							t.Fatalf("InstallTerminal during restore: %v", err)
						}
					}

					target := New()
					if err := target.AdoptRecovery(prepared); err != nil {
						t.Fatalf("AdoptRecovery into empty model failed: %v", err)
					}
					// Adopting into a non-empty model must fail and leave target untouched.
					if wsCount > 0 {
						beforeRev := target.Revision()
						if err := target.AdoptRecovery(prepared); err == nil {
							t.Fatal("AdoptRecovery succeeded on non-empty model")
						}
						if target.Revision() != beforeRev {
							t.Fatal("failed AdoptRecovery mutated revision")
						}
					}

					reExported := target.ExportLayout("dst-instance")
					if err := reExported.Validate(); err != nil {
						t.Fatalf("re-exported layout invalid: %v", err)
					}
					// Strip freshly minted terminal SurfaceIDs before structural comparison.
					normalizeSurface := func(l *RecoveryLayout) {
						var walk func(*RecoveryNode)
						walk = func(n *RecoveryNode) {
							if n.PaneID != uuid.Nil {
								if n.Terminal {
									n.SurfaceID = uuid.Nil
								}
								return
							}
							walk(n.First)
							walk(n.Second)
						}
						for _, w := range l.Workspaces {
							for _, tab := range w.Tabs {
								walk(tab.Tree)
							}
						}
					}
					normalizeSurface(&exported)
					normalizeSurface(&reExported)
					if !reflect.DeepEqual(exported.ActiveWorkspace, reExported.ActiveWorkspace) ||
						!reflect.DeepEqual(exported.Workspaces, reExported.Workspaces) {
						t.Fatalf("round-trip topology diverged:\nbefore=%+v\nafter=%+v", exported, reExported)
					}
				}
			}
		}
	}

	// Negative validation matrix: every structural violation must be rejected.
	validBase := func() RecoveryLayout {
		m := New()
		wid := m.CreateWorkspace("w")
		_, root, _ := m.CreateTab(wid, "t", false)
		second, _ := m.SplitPane(root, "right")
		_ = m.InstallTerminal(second, TerminalMeta{
			TerminalID: uuid.New(),
			SessionID:  uuid.New(),
			Program:    "/bin/sh",
			CWD:        "/tmp",
			Size:       goprotocol.TerminalSize{Columns: 80, Lines: 24},
		})
		return m.ExportLayout("inst")
	}

	nonV4 := uuid.MustParse("00000000-0000-1000-8000-000000000001")
	mutations := []struct {
		name   string
		mutate func(*RecoveryLayout)
	}{
		{"wrong schema", func(d *RecoveryLayout) { d.Schema = RecoverySchema + 1 }},
		{"nil recovery id", func(d *RecoveryLayout) { d.ID = uuid.Nil }},
		{"too many workspaces", func(d *RecoveryLayout) {
			d.Workspaces = make([]RecoveryWorkspace, 129)
		}},
		{"non-v4 workspace id", func(d *RecoveryLayout) {
			d.Workspaces[0].ID = nonV4
			d.ActiveWorkspace = ptr(nonV4)
		}},
		{"duplicate pane/surface id", func(d *RecoveryLayout) {
			d.Workspaces[0].Tabs[0].Tree.First.SurfaceID = d.Workspaces[0].Tabs[0].Tree.First.PaneID
		}},
		{"duplicate workspace/tab id", func(d *RecoveryLayout) {
			id := d.Workspaces[0].ID
			d.Workspaces[0].Tabs[0].ID = id
			d.Workspaces[0].ActiveTab = ptr(id)
		}},
		{"nil tree", func(d *RecoveryLayout) { d.Workspaces[0].Tabs[0].Tree = nil }},
		{"excessive depth", func(d *RecoveryLayout) {
			leaf := d.Workspaces[0].Tabs[0].Tree.First
			cur := leaf
			for i := 0; i < 66; i++ {
				cur = &RecoveryNode{Axis: "horizontal", Ratio: 0.5, First: cur, Second: &RecoveryNode{PaneID: uuid.New(), SurfaceID: uuid.New()}}
			}
			d.Workspaces[0].Tabs[0].Tree = cur
		}},
		{"mixed leaf/split", func(d *RecoveryLayout) {
			d.Workspaces[0].Tabs[0].Tree.First.Axis = "horizontal"
		}},
		{"relative terminal cwd", func(d *RecoveryLayout) {
			d.Workspaces[0].Tabs[0].Tree.Second.CWD = "relative/dir"
		}},
		{"invalid split axis", func(d *RecoveryLayout) {
			d.Workspaces[0].Tabs[0].Tree.Axis = "diagonal"
		}},
		{"ratio too low", func(d *RecoveryLayout) {
			d.Workspaces[0].Tabs[0].Tree.Ratio = 0.04
		}},
		{"ratio too high", func(d *RecoveryLayout) {
			d.Workspaces[0].Tabs[0].Tree.Ratio = 0.96
		}},
		{"ratio NaN", func(d *RecoveryLayout) {
			d.Workspaces[0].Tabs[0].Tree.Ratio = float32(math.NaN())
		}},
		{"terminal data on split", func(d *RecoveryLayout) {
			d.Workspaces[0].Tabs[0].Tree.Terminal = true
		}},
		{"active pane outside tab", func(d *RecoveryLayout) {
			d.Workspaces[0].Tabs[0].ActivePane = uuid.New()
		}},
		{"nil active tab on nonempty workspace", func(d *RecoveryLayout) {
			d.Workspaces[0].ActiveTab = nil
		}},
		{"unknown active tab", func(d *RecoveryLayout) {
			d.Workspaces[0].ActiveTab = ptr(uuid.New())
		}},
		{"empty workspace with active tab", func(d *RecoveryLayout) {
			d.Workspaces[0].Tabs = nil
		}},
		{"nil active workspace on nonempty layout", func(d *RecoveryLayout) {
			d.ActiveWorkspace = nil
		}},
		{"unknown active workspace", func(d *RecoveryLayout) {
			d.ActiveWorkspace = ptr(uuid.New())
		}},
		{"empty layout with active workspace", func(d *RecoveryLayout) {
			d.Workspaces = nil
		}},
		{"agent osc on split node", func(d *RecoveryLayout) {
			p := 3
			d.Workspaces[0].Tabs[0].Tree.AgentOSC = &RecoveryAgentOSC{Progress: &p}
		}},
		{"agent osc on non-terminal leaf", func(d *RecoveryLayout) {
			d.Workspaces[0].Tabs[0].Tree.First.AgentOSC = &RecoveryAgentOSC{ProgramState: "working"}
		}},
		{"agent osc progress too low", func(d *RecoveryLayout) {
			p := -1
			d.Workspaces[0].Tabs[0].Tree.Second.AgentOSC = &RecoveryAgentOSC{Progress: &p}
		}},
		{"agent osc progress too high", func(d *RecoveryLayout) {
			p := 5
			d.Workspaces[0].Tabs[0].Tree.Second.AgentOSC = &RecoveryAgentOSC{Progress: &p}
		}},
		{"agent osc invalid program state", func(d *RecoveryLayout) {
			d.Workspaces[0].Tabs[0].Tree.Second.AgentOSC = &RecoveryAgentOSC{ProgramState: "clear"}
		}},
		{"agent osc app without state", func(d *RecoveryLayout) {
			d.Workspaces[0].Tabs[0].Tree.Second.AgentOSC = &RecoveryAgentOSC{ProgramApp: "pi"}
		}},
		{"agent osc invalid app chars", func(d *RecoveryLayout) {
			d.Workspaces[0].Tabs[0].Tree.Second.AgentOSC = &RecoveryAgentOSC{ProgramState: "working", ProgramApp: "bad app"}
		}},
		{"agent osc app too long", func(d *RecoveryLayout) {
			d.Workspaces[0].Tabs[0].Tree.Second.AgentOSC = &RecoveryAgentOSC{ProgramState: "working", ProgramApp: "abcdefghijklmnopqrstuvwxyz0123456"}
		}},
	}
	for _, tc := range mutations {
		d := validBase()
		tc.mutate(&d)
		if err := d.Validate(); err == nil {
			t.Fatalf("mutation %q unexpectedly passed Validate()", tc.name)
		}
		if _, _, err := RecoveryModel(d); err == nil {
			t.Fatalf("mutation %q unexpectedly passed RecoveryModel()", tc.name)
		}
	}
	t.Logf("roundTrips=%d negativeMutations=%d", roundTrips, len(mutations))
}

func TestRecoveryAgentOSCValidationAndSequence(t *testing.T) {
	var nilOSC *RecoveryAgentOSC
	if err := nilOSC.Validate(); err != nil || nilOSC.Sequence() != "" {
		t.Fatalf("nil AgentOSC: err=%v seq=%q", err, nilOSC.Sequence())
	}
	p3 := 3
	cases := []struct {
		name string
		osc  RecoveryAgentOSC
		want string
	}{
		{"empty", RecoveryAgentOSC{}, ""},
		{"progress_only", RecoveryAgentOSC{Progress: &p3}, "\x1b]9;4;3\x1b\\"},
		{"program_only", RecoveryAgentOSC{ProgramState: "blocked"}, "\x1b]7501;state=blocked\x1b\\"},
		{"program_with_app", RecoveryAgentOSC{ProgramState: "working", ProgramApp: "pi"}, "\x1b]7501;state=working:app=pi\x1b\\"},
		{"both", RecoveryAgentOSC{Progress: &p3, ProgramState: "done", ProgramApp: "antigravity"}, "\x1b]9;4;3\x1b\\\x1b]7501;state=done:app=antigravity\x1b\\"},
	}
	for _, tc := range cases {
		if err := tc.osc.Validate(); err != nil {
			t.Fatalf("%s: unexpected Validate error: %v", tc.name, err)
		}
		if got := tc.osc.Sequence(); got != tc.want {
			t.Fatalf("%s: Sequence()=%q want %q", tc.name, got, tc.want)
		}
	}
	bad := RecoveryAgentOSC{ProgramState: "clear"}
	if bad.Sequence() != "" {
		t.Fatalf("invalid AgentOSC produced sequence %q", bad.Sequence())
	}
}
