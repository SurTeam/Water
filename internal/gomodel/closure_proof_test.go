package gomodel

import (
	"math"
	"slices"
	"testing"

	"github.com/SurTeam/Water/internal/goagent"
	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/google/uuid"
)

// Each step selects a leaf by creation order and a split axis. Splitting
// right/down suffices to generate every ordered, axis-labelled tree up to
// renaming of distinct UUIDs. The oracle uses a flat display order.
func TestClosureProof(t *testing.T) {
	const maxLeaves = 4
	histories, transitions := 0, 0
	var enumerate func([]int)
	enumerate = func(path []int) {
		n := len(path) + 1
		histories++
		for focus := 0; focus < n; focus++ {
			for target := 0; target < n; target++ {
				for _, action := range []string{"close", "exit", "replace"} {
					checkClosure(t, path, focus, target, action)
					transitions++
				}
			}
		}
		if n < maxLeaves {
			for step := 0; step < 2*n; step++ {
				enumerate(append(path, step))
			}
		}
	}
	enumerate(nil)
	// H(n+1) = 2n H(n), with n² focus/target pairs per history.
	if histories != 59 || transitions != 2547 {
		t.Fatalf("histories=%d transitions=%d", histories, transitions)
	}
	// Also exhaustively cover all four split directions (including left/up
	// where newFirst=true) up to 3 leaves to verify both SplitLeaf branches
	// and exact display-order insertion before/after the parent leaf.
	dirHistories, dirTransitions := 0, 0
	var enumerate4 func([]int)
	enumerate4 = func(path []int) {
		n := len(path) + 1
		dirHistories++
		for focus := 0; focus < n; focus++ {
			for target := 0; target < n; target++ {
				for _, action := range []string{"close", "exit", "replace"} {
					checkClosureDirections(t, path, focus, target, action)
					dirTransitions++
				}
			}
		}
		if n < 3 {
			for step := 0; step < 4*n; step++ {
				enumerate4(append(path, step))
			}
		}
	}
	enumerate4(nil)
	// 1 + 4 + 32 = 37 histories; 1*1*3 + 4*4*3 + 32*9*3 = 915 transitions.
	if dirHistories != 37 || dirTransitions != 915 {
		t.Fatalf("dirHistories=%d dirTransitions=%d", dirHistories, dirTransitions)
	}
	t.Logf("histories=%d transitions=%d dirHistories=%d dirTransitions=%d", histories, transitions, dirHistories, dirTransitions)
}

func checkClosureDirections(t *testing.T, path []int, focus, target int, action string) {
	t.Helper()
	dirs := []string{"left", "right", "up", "down"}
	m := New()
	wid := m.CreateWorkspace("")
	tab, root, err := m.CreateTab(wid, "", false)
	if err != nil {
		t.Fatal(err)
	}
	ids := []uuid.UUID{root}
	order := slices.Clone(ids)
	for _, step := range path {
		parent := ids[step/4]
		dir := dirs[step%4]
		child, err := m.SplitPane(parent, dir)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, child)
		idx := slices.Index(order, parent)
		if dir == "left" || dir == "up" {
			order = slices.Insert(order, idx, child)
		} else {
			order = slices.Insert(order, idx+1, child)
		}
	}
	verifyClosureAction(t, m, wid, tab, ids, order, path, focus, target, action)
}

func TestMultiTabClosureProof(t *testing.T) {
	cases := 0
	for tabCount := 1; tabCount <= 4; tabCount++ {
		for activeIdx := 0; activeIdx < tabCount; activeIdx++ {
			for victimIdx := 0; victimIdx < tabCount; victimIdx++ {
				for _, method := range []string{"close_tab", "close_final_pane", "auto_close_terminal"} {
					cases++
					m := New()
					otherW := m.CreateWorkspace("other")
					otherTab, _, err := m.CreateTab(otherW, "other-tab", false)
					if err != nil {
						t.Fatal(err)
					}
					wid := m.CreateWorkspace("main")
					tabs := make([]uuid.UUID, tabCount)
					panes := make([]uuid.UUID, tabCount)
					terms := make([]uuid.UUID, tabCount)
					for i := 0; i < tabCount; i++ {
						tid, pid, err := m.CreateTab(wid, "", false)
						if err != nil {
							t.Fatal(err)
						}
						termID := uuid.New()
						if err := m.InstallTerminal(pid, TerminalMeta{
							TerminalID: termID,
							SessionID:  uuid.New(),
							Program:    "/bin/sh",
							Size:       goprotocol.TerminalSize{Columns: 80, Lines: 24},
						}); err != nil {
							t.Fatal(err)
						}
						tabs[i], panes[i], terms[i] = tid, pid, termID
					}
					if err := m.ActivateTab(tabs[activeIdx]); err != nil {
						t.Fatal(err)
					}
					victimTab, victimPane, victimTerm := tabs[victimIdx], panes[victimIdx], terms[victimIdx]
					switch method {
					case "close_tab":
						gotTerms, err := m.CloseTab(victimTab)
						if err != nil || !slices.Equal(gotTerms, []uuid.UUID{victimTerm}) {
							t.Fatalf("CloseTab failed: terms=%v err=%v", gotTerms, err)
						}
					case "close_final_pane":
						gotTerms, err := m.ClosePane(victimPane)
						if err != nil || !slices.Equal(gotTerms, []uuid.UUID{victimTerm}) {
							t.Fatalf("ClosePane failed: terms=%v err=%v", gotTerms, err)
						}
					case "auto_close_terminal":
						m.SetTerminalExit(victimTerm, nil)
						if !m.AutoCloseExitedTerminal(victimTerm) {
							t.Fatal("AutoCloseExitedTerminal returned false")
						}
					}
					if m.tabs[victimTab] != nil || m.panes[victimPane] != nil {
						t.Fatalf("tabCount=%d active=%d victim=%d method=%s: leaked victim", tabCount, activeIdx, victimIdx, method)
					}
					if m.tabs[otherTab] == nil {
						t.Fatal("unrelated workspace tab removed")
					}
					remainingTabs := slices.Delete(slices.Clone(tabs), victimIdx, victimIdx+1)
					remainingPanes := slices.Delete(slices.Clone(panes), victimIdx, victimIdx+1)
					state := m.Dump()
					if state.ActiveWorkspace == nil || *state.ActiveWorkspace != wid || state.Workspace == nil || state.Workspace.ID != wid {
						t.Fatalf("tabCount=%d active=%d victim=%d method=%s: active workspace changed", tabCount, activeIdx, victimIdx, method)
					}
					gotTabIDs := make([]uuid.UUID, len(state.Workspace.Tabs))
					for i, td := range state.Workspace.Tabs {
						gotTabIDs[i] = td.ID
					}
					if !slices.Equal(gotTabIDs, remainingTabs) {
						t.Fatalf("tabCount=%d active=%d victim=%d method=%s: tabs=%v want %v", tabCount, activeIdx, victimIdx, method, gotTabIDs, remainingTabs)
					}
					if len(remainingTabs) == 0 {
						if state.Workspace.ActiveTab != nil || state.FocusedPane != nil {
							t.Fatalf("tabCount=%d active=%d victim=%d method=%s: non-nil active on empty workspace", tabCount, activeIdx, victimIdx, method)
						}
						continue
					}
					wantTab := tabs[activeIdx]
					wantPane := panes[activeIdx]
					if victimIdx == activeIdx {
						wantTab = remainingTabs[len(remainingTabs)-1]
						wantPane = remainingPanes[len(remainingPanes)-1]
					}
					if state.Workspace.ActiveTab == nil || *state.Workspace.ActiveTab != wantTab {
						t.Fatalf("tabCount=%d active=%d victim=%d method=%s: activeTab=%v want %s", tabCount, activeIdx, victimIdx, method, state.Workspace.ActiveTab, wantTab)
					}
					if state.FocusedPane == nil || *state.FocusedPane != wantPane {
						t.Fatalf("tabCount=%d active=%d victim=%d method=%s: focusedPane=%v want %s", tabCount, activeIdx, victimIdx, method, state.FocusedPane, wantPane)
					}
				}
			}
		}
	}
	if cases != 90 {
		t.Fatalf("cases=%d want 90", cases)
	}
}

func assertModelInvariants(t *testing.T, m *Model, label string) {
	t.Helper()
	if len(m.workspaceOrder) != len(m.workspaces) {
		t.Fatalf("%s: workspaceOrder=%d workspaces=%d", label, len(m.workspaceOrder), len(m.workspaces))
	}
	if len(m.workspaceOrder) == 0 {
		if m.activeWorkspace != nil {
			t.Fatalf("%s: activeWorkspace non-nil on empty model", label)
		}
	} else if m.activeWorkspace == nil || m.workspaces[*m.activeWorkspace] == nil {
		t.Fatalf("%s: invalid activeWorkspace %v", label, m.activeWorkspace)
	}
	seenTabs := map[uuid.UUID]bool{}
	seenPanes := map[uuid.UUID]bool{}
	for _, wid := range m.workspaceOrder {
		w := m.workspaces[wid]
		if w == nil || w.ID != wid {
			t.Fatalf("%s: workspace %s corrupt", label, wid)
		}
		if len(w.Tabs) == 0 {
			if w.ActiveTab != nil {
				t.Fatalf("%s: empty workspace %s has activeTab", label, wid)
			}
			continue
		}
		if w.ActiveTab == nil || !slices.Contains(w.Tabs, *w.ActiveTab) {
			t.Fatalf("%s: workspace %s invalid activeTab %v", label, wid, w.ActiveTab)
		}
		for _, tid := range w.Tabs {
			if seenTabs[tid] {
				t.Fatalf("%s: duplicate tab %s", label, tid)
			}
			seenTabs[tid] = true
			tab := m.tabs[tid]
			if tab == nil || tab.Root == nil {
				t.Fatalf("%s: missing tab %s", label, tid)
			}
			var leaves []uuid.UUID
			var checkNode func(*Node)
			checkNode = func(n *Node) {
				if n == nil {
					t.Fatalf("%s: nil tree node", label)
				}
				if n.Leaf != nil {
					if n.First != nil || n.Second != nil {
						t.Fatalf("%s: mixed leaf/split", label)
					}
					if m.panes[*n.Leaf] == nil {
						t.Fatalf("%s: leaf %s missing pane", label, *n.Leaf)
					}
					if seenPanes[*n.Leaf] {
						t.Fatalf("%s: duplicate pane %s", label, *n.Leaf)
					}
					seenPanes[*n.Leaf] = true
					leaves = append(leaves, *n.Leaf)
					return
				}
				if math.IsNaN(float64(n.Ratio)) || n.Ratio < 0.05 || n.Ratio > 0.95 {
					t.Fatalf("%s: invalid split ratio %v", label, n.Ratio)
				}
				checkNode(n.First)
				checkNode(n.Second)
			}
			checkNode(tab.Root)
			if !slices.Contains(leaves, tab.ActivePane) {
				t.Fatalf("%s: tab %s activePane %s not in leaves %v", label, tid, tab.ActivePane, leaves)
			}
		}
	}
	if len(seenTabs) != len(m.tabs) {
		t.Fatalf("%s: leaked tabs: reachable=%d map=%d", label, len(seenTabs), len(m.tabs))
	}
	if len(seenPanes) != len(m.panes) {
		t.Fatalf("%s: leaked panes: reachable=%d map=%d", label, len(seenPanes), len(m.panes))
	}
}

// Exhaustively verify MovePaneToWorkspace, PromotePaneToTab, CloseWorkspace,
// ReorderWorkspace, ResizeSplit, and AdjustSplit preserve all model invariants,
// active-selection closure, ratio bounds (including NaN), and terminal identity.
func TestModelOperationsProof(t *testing.T) {
	// 1. MovePaneToWorkspace & PromotePaneToTab across single-pane and split tabs,
	// active vs non-active source tabs, preserving terminal & agent identity.
	for _, splitCount := range []int{1, 2, 3} {
		for _, sourceTabIdx := range []int{0, 1} {
			for victimIdx := 0; victimIdx < splitCount; victimIdx++ {
				m := New()
				w1 := m.CreateWorkspace("one")
				w2 := m.CreateWorkspace("two")
				_, _, _ = m.CreateTab(w1, "extra", false)
				_, root, _ := m.CreateTab(w1, "src", false)
				panes := []uuid.UUID{root}
				for i := 1; i < splitCount; i++ {
					p, err := m.SplitPane(panes[i-1], "right")
					if err != nil {
						t.Fatal(err)
					}
					panes = append(panes, p)
				}
				victim := panes[victimIdx]
				termID := uuid.New()
				if err := m.InstallTerminal(victim, TerminalMeta{
					TerminalID:  termID,
					SessionID:   uuid.New(),
					Program:     "codex",
					ProcessName: "codex",
					Size:        goprotocol.TerminalSize{Columns: 80, Lines: 24},
					Agent:       &goagent.DetectedAgent{Kind: goagent.Codex},
				}); err != nil {
					t.Fatal(err)
				}
				if sourceTabIdx == 0 {
					_ = m.ActivateTab(m.workspaces[w1].Tabs[0])
				} else {
					_ = m.ActivateTab(m.workspaces[w1].Tabs[1])
				}

				// PromotePaneToTab: no-op on single pane, promotes on split tab.
				promoteMove, promoted, err := m.PromotePaneToTab(victim)
				if err != nil {
					t.Fatal(err)
				}
				if promoted != (splitCount > 1) {
					t.Fatalf("splitCount=%d promoted=%v", splitCount, promoted)
				}
				if promoted && promoteMove.TargetTabID == uuid.Nil {
					t.Fatal("missing promoted tab")
				}
				if got, ok := m.TerminalForPane(victim); !ok || got != termID {
					t.Fatalf("terminal lost on promote: %s %v", got, ok)
				}
				assertModelInvariants(t, m, "after-promote")

				// MovePaneToWorkspace to same workspace is no-op; to w2 moves & preserves terminal.
				if _, moved, err := m.MovePaneToWorkspace(victim, w1); err != nil || moved {
					t.Fatalf("same-workspace move: moved=%v err=%v", moved, err)
				}
				move, moved, err := m.MovePaneToWorkspace(victim, w2)
				if err != nil || !moved || move.TargetTabID == uuid.Nil {
					t.Fatalf("cross-workspace move: move=%+v moved=%v err=%v", move, moved, err)
				}
				if got, ok := m.TerminalForPane(victim); !ok || got != termID {
					t.Fatalf("terminal lost on move: %s %v", got, ok)
				}
				assertModelInvariants(t, m, "after-move")
			}
		}
	}

	// 2. CloseWorkspace & ReorderWorkspace across 1..4 workspaces.
	for count := 1; count <= 4; count++ {
		for activeIdx := 0; activeIdx < count; activeIdx++ {
			for victimIdx := 0; victimIdx < count; victimIdx++ {
				m := New()
				wids := make([]uuid.UUID, count)
				terms := make([]uuid.UUID, count)
				for i := 0; i < count; i++ {
					wids[i] = m.CreateWorkspace("")
					_, p, _ := m.CreateTab(wids[i], "", false)
					terms[i] = uuid.New()
					_ = m.InstallTerminal(p, TerminalMeta{TerminalID: terms[i], SessionID: uuid.New(), Program: "/bin/sh", Size: goprotocol.TerminalSize{Columns: 80, Lines: 24}})
				}
				_ = m.ActivateWorkspace(wids[activeIdx])
				// Exercise ReorderWorkspace clamping before closing.
				for _, target := range []int{-2, 0, count - 1, count + 5} {
					if err := m.ReorderWorkspace(wids[0], target); err != nil {
						t.Fatal(err)
					}
					assertModelInvariants(t, m, "reorder")
				}
				// Restore canonical order then close victim.
				_ = m.ReorderWorkspace(wids[0], 0)
				gotTerms, err := m.CloseWorkspace(wids[victimIdx])
				if err != nil || !slices.Equal(gotTerms, []uuid.UUID{terms[victimIdx]}) {
					t.Fatalf("CloseWorkspace terms=%v err=%v", gotTerms, err)
				}
				assertModelInvariants(t, m, "close-workspace")
			}
		}
	}

	// 3. ResizeSplit & AdjustSplit clamping, accumulation, NaN safety, and leaf rejection.
	m := New()
	wid := m.CreateWorkspace("test")
	tab, pane, _ := m.CreateTab(wid, "test", false)
	right, _ := m.SplitPane(pane, "right")
	_, _ = m.SplitPane(right, "down")
	for i := 0; i < 4; i++ {
		if err := m.AdjustSplit(tab, []bool{true}, .02); err != nil {
			t.Fatal(err)
		}
	}
	if math.Abs(float64(m.tabs[tab].Root.Second.Ratio-.58)) > 1e-6 || m.tabs[tab].Root.Ratio != .5 {
		t.Fatalf("unexpected ratios: root=%v second=%v", m.tabs[tab].Root.Ratio, m.tabs[tab].Root.Second.Ratio)
	}
	for _, r := range []float32{-10, 0, 0.04, 0.05, 0.5, 0.95, 0.96, 10, float32(math.NaN())} {
		if err := m.ResizeSplit(tab, []bool{true}, r); err != nil {
			t.Fatal(err)
		}
		assertModelInvariants(t, m, "resize-split")
		if err := m.ResizePane(right, r); err != nil {
			t.Fatal(err)
		}
		assertModelInvariants(t, m, "resize-pane")
	}
	for _, delta := range []float32{-5, -1, 0, 0.2, 1, 5} {
		if err := m.AdjustSplit(tab, []bool{true}, delta); err != nil {
			t.Fatal(err)
		}
		assertModelInvariants(t, m, "adjust-split")
	}
	if err := m.AdjustSplit(tab, []bool{true}, float32(math.NaN())); err == nil {
		t.Fatal("AdjustSplit accepted NaN delta")
	}
	if err := m.AdjustSplit(tab, []bool{false}, .01); err == nil {
		t.Fatal("AdjustSplit accepted leaf path")
	}
	if err := m.ResizeSplit(tab, []bool{false}, .5); err == nil {
		t.Fatal("ResizeSplit accepted leaf path")
	}
}

func checkClosure(t *testing.T, path []int, focus, target int, action string) {
	t.Helper()
	m := New()
	wid := m.CreateWorkspace("")
	tab, root, err := m.CreateTab(wid, "", false)
	if err != nil {
		t.Fatal(err)
	}
	ids := []uuid.UUID{root}
	order := slices.Clone(ids)
	for _, step := range path {
		parent := ids[step/2]
		child, err := m.SplitPane(parent, []string{"right", "down"}[step%2])
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, child)
		order = slices.Insert(order, slices.Index(order, parent)+1, child)
	}
	verifyClosureAction(t, m, wid, tab, ids, order, path, focus, target, action)
}

func verifyClosureAction(t *testing.T, m *Model, wid, tab uuid.UUID, ids, order []uuid.UUID, path []int, focus, target int, action string) {
	t.Helper()
	active, victim := ids[focus], ids[target]
	if m.tabs[tab].ActivePane != active {
		if err := m.FocusPane(active); err != nil {
			t.Fatal(err)
		}
	}
	fail := func(reason string) {
		t.Fatalf("splits=%v focus=%d target=%d action=%s: %s", path, focus, target, action, reason)
	}
	term := uuid.New()
	install := func(id uuid.UUID) {
		if err := m.InstallTerminal(victim, TerminalMeta{TerminalID: id, SessionID: uuid.New(), Program: "/bin/sh", Size: goprotocol.TerminalSize{Columns: 80, Lines: 24}}); err != nil {
			t.Fatal(err)
		}
		if p, ok := m.PaneForTerminal(id); !ok || p != victim {
			fail("missing installed terminal")
		}
	}
	switch action {
	case "close":
		if _, err := m.ClosePane(victim); err != nil {
			t.Fatal(err)
		}
	case "exit", "replace":
		install(term)
		if action == "replace" {
			install(uuid.New())
		}
		before := m.Dump().StateRevision
		m.SetTerminalExit(term, nil)
		if action == "exit" && !m.panes[victim].Terminal.Exited {
			fail("exit not marked")
		}
		if m.AutoCloseExitedTerminal(term) != (action == "exit") {
			fail("wrong close decision")
		}
		if _, ok := m.PaneForTerminal(term); ok {
			fail("retired terminal retained")
		}
		if action == "replace" && (m.Dump().StateRevision != before || m.panes[victim].Terminal.Exited) {
			fail("retired exit modified successor")
		}
	}
	if action != "replace" {
		i := slices.Index(order, victim)
		order = slices.Delete(order, i, i+1)
		if m.panes[victim] != nil {
			fail("pane retained")
		}
		if active == victim && len(order) > 0 {
			active = order[0]
		}
	}
	state := m.Dump()
	if len(state.Workspaces) != 1 || state.Workspaces[0].ID != wid || state.Workspace == nil || state.Workspace.ID != wid || len(m.panes) != len(order) {
		fail("wrong workspace or pane count")
	}
	if len(order) == 0 {
		if len(m.tabs) != 0 || len(state.Workspaces[0].Tabs) != 0 || len(state.Workspace.Tabs) != 0 || state.Workspace.ActiveTab != nil || state.FocusedPane != nil {
			fail("last tab retained")
		}
		return
	}
	if len(m.tabs) != 1 || len(state.Workspace.Tabs) != 1 || state.Workspace.Tabs[0].ID != tab || state.FocusedPane == nil || *state.FocusedPane != active {
		fail("tab or focus changed")
	}
	var leaves []uuid.UUID
	var walk func(*Node)
	walk = func(n *Node) {
		if n == nil {
			fail("missing child")
		}
		if n.Leaf != nil {
			if n.First != nil || n.Second != nil || m.panes[*n.Leaf] == nil {
				fail("invalid leaf")
			}
			leaves = append(leaves, *n.Leaf)
			return
		}
		walk(n.First)
		walk(n.Second)
	}
	walk(m.tabs[tab].Root)
	if !slices.Equal(order, leaves) {
		fail("surviving leaves not in display order")
	}
}
