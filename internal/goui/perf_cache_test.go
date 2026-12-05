package goui

import (
	"encoding/json"
	"testing"

	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/google/uuid"
)

func TestTerminalProcessRunningWithoutJSONUnmarshal(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{`"running"`, true},
		{`  "running"  `, true},
		{`"exited"`, false},
		{`{"exited":{"code":0}}`, false},
		{``, false},
	} {
		if got := terminalProcessRunning(json.RawMessage(tc.raw)); got != tc.want {
			t.Fatalf("terminalProcessRunning(%q) = %t, want %t", tc.raw, got, tc.want)
		}
	}
}

func TestParsedStateCacheReusesRevisionAndInvalidatesOnChange(t *testing.T) {
	wsID, tabID, paneID, termID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	makeState := func(rev uint64, proc string) gomodel.StateDump {
		tree, err := json.Marshal(paneTree{
			Type:   "leaf",
			PaneID: paneID,
			Terminal: &terminalProjection{
				Summary: terminalSummary{
					TerminalID:  termID,
					Process:     json.RawMessage(`"running"`),
					ProcessName: proc,
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return gomodel.StateDump{
			StateRevision: rev,
			Workspaces: []gomodel.WorkspaceDump{{
				ID:    wsID,
				Title: "ws",
				Tabs:  []gomodel.TabDump{{ID: tabID, Tree: tree}},
			}},
		}
	}

	c := &WorkspaceClient{}
	s1 := makeState(1, "cargo")
	first := c.parsedState(s1)
	second := c.parsedState(s1)
	if first != second {
		t.Fatal("parsedState did not reuse cache for identical revision")
	}
	if len(first.commands) != 1 || first.commands[0].name != "cargo" {
		t.Fatalf("unexpected commands: %+v", first.commands)
	}
	if tree := c.cachedTabTree(s1, s1.Workspaces[0].Tabs[0]); tree == nil || tree.PaneID != paneID {
		t.Fatalf("unexpected cached tab tree: %+v", tree)
	}

	s2 := makeState(2, "make")
	third := c.parsedState(s2)
	if third == first || len(third.commands) != 1 || third.commands[0].name != "make" {
		t.Fatalf("parsedState did not refresh on revision bump: %+v", third.commands)
	}

	// Synthetic zero-revision states used by unit tests must not be pinned.
	z1 := makeState(0, "alpha")
	z2 := makeState(0, "beta")
	if c.parsedState(z1).commands[0].name != "alpha" || c.parsedState(z2).commands[0].name != "beta" {
		t.Fatal("zero-revision synthetic state was cached across mutations")
	}
}

func TestIsPlainASCIINoLigature(t *testing.T) {
	for _, s := range []string{"a", "hello world 12345", "Row 01: Frame 42 (ok)", "a-b_c.d/e"} {
		if !isPlainASCIINoLigature(s) {
			t.Fatalf("expected plain ASCII fast path for %q", s)
		}
	}
	for _, s := range []string{"", "a -> b", "x == y", "a != b", "foo::bar", "// comment", "中文", "cafe\u0301", "\t"} {
		if isPlainASCIINoLigature(s) {
			t.Fatalf("expected full shaping path for %q", s)
		}
	}
}
