package goui

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/SurTeam/Water/internal/goagent"
	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/google/uuid"
)

func TestAgentRuleForProcessOptimizesDirectAndRuntimeProcesses(t *testing.T) {
	cases := []struct {
		name    string
		process goagent.Process
		want    []goagent.Condition
	}{
		{
			name:    "direct binary drops transient flags",
			process: goagent.Process{PID: 1234, Started: "t", Name: "agy", Args: []string{"/Users/me/.local/bin/agy", "--dangerously-skip-permissions", "--resume", "abc"}},
			want:    []goagent.Condition{{Field: "executable", Op: "exact", Value: "agy"}},
		},
		{
			name:    "direct binary tolerates many or oversized args",
			process: goagent.Process{Name: "custom-runner", Args: []string{"custom-runner", "", strings.Repeat("x", 600), "a", "b", "c", "d", "e", "f", "g", "h"}},
			want:    []goagent.Condition{{Field: "executable", Op: "exact", Value: "custom-runner"}},
		},
		{
			name:    "node script keeps script path and drops trailing flags",
			process: goagent.Process{Name: "node", Args: []string{"/opt/bin/node", "--experimental-vm-modules", "/opt/agent/cli.js", "--port", "3000"}},
			want: []goagent.Condition{
				{Field: "executable", Op: "exact", Value: "node"},
				{Field: "path", Op: "exact", Value: "/opt/agent/cli.js"},
			},
		},
		{
			name:    "python module keeps -m and module name",
			process: goagent.Process{Name: "python3", Args: []string{"python3", "-u", "-m", "my_agent", "--model", "o3"}},
			want: []goagent.Condition{
				{Field: "executable", Op: "exact", Value: "python3"},
				{Field: "argument", Op: "exact", Value: "-m"},
				{Field: "argument", Op: "exact", Value: "my_agent"},
			},
		},
		{
			name:    "env skips env vars and flags",
			process: goagent.Process{Name: "env", Args: []string{"env", "FOO=bar", "/opt/bin/my-agent", "--debug"}},
			want: []goagent.Condition{
				{Field: "executable", Op: "exact", Value: "env"},
				{Field: "path", Op: "exact", Value: "/opt/bin/my-agent"},
			},
		},
		{
			name:    "uv run keeps subcommand and target",
			process: goagent.Process{Name: "uv", Args: []string{"uv", "run", "my-agent", "--verbose"}},
			want: []goagent.Condition{
				{Field: "executable", Op: "exact", Value: "uv"},
				{Field: "argument", Op: "exact", Value: "run"},
				{Field: "argument", Op: "exact", Value: "my-agent"},
			},
		},
		{
			name:    "process without args",
			process: goagent.Process{Name: "agent"},
			want:    []goagent.Condition{{Field: "executable", Op: "exact", Value: "agent"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rule, err := agentRuleForProcess(tc.process)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(rule.All, tc.want) {
				t.Fatalf("got %#v, want %#v", rule.All, tc.want)
			}
			profile := goagent.Builtins()[0]
			profile.Rules = []goagent.Rule{rule}
			registry, err := goagent.Compile(goagent.Config{Overrides: []goagent.Override{{ID: profile.ID, Rules: &profile.Rules}}})
			if err != nil {
				t.Fatal(err)
			}
			if registry.Diagnose(tc.process).Selected == nil {
				t.Fatal("generated rule does not match source process")
			}
		})
	}
	if _, err := agentRuleForProcess(goagent.Process{}); err == nil {
		t.Fatal("empty process name accepted")
	}
}

func sampleClient(t *testing.T) *WorkspaceClient {
	t.Helper()
	c := NewWorkspaceClientWithConnection(nil, nil, goconfig.Default(), "")
	t.Cleanup(c.Close)
	c.openSettings()
	c.settings.agents.loaded = true
	c.settings.agentFields(goagent.Codex)
	pane := uuid.New()
	c.state.FocusedPane = &pane
	c.settings.openAgentRules()
	return c
}

func TestAgentRuleSampleReplacesOnlySelectedRuleAndCapturesOSCAppOnApply(t *testing.T) {
	c := sampleClient(t)
	s := &c.settings
	before := cloneAgentRules(s.agents.rules)
	s.agentRuleAction("add-rule")
	ruleValue(s, "manual draft")
	e := s.agents.rulesEditor
	e.sampling = true
	process := goagent.Process{Name: "agy", Args: []string{"agy", "--dangerously-skip-permissions"}}
	c.applyAgentRuleSample(agentPanelResult{rulesEditor: e, samplePane: *c.state.FocusedPane, diagnostic: &goagent.Diagnostic{Process: process}, oscApp: "antigravity"})
	want, _ := agentRuleForProcess(process)
	if e.sampling || !reflect.DeepEqual(e.rules[len(e.rules)-1], want) || !reflect.DeepEqual(e.rules[:len(before)], before) {
		t.Fatal("autofill replaced the wrong rules")
	}
	if !reflect.DeepEqual(s.agents.rules, before) || s.agentFieldText("OSCApp") != "" {
		t.Fatal("autofill prematurely applied to parent draft")
	}
	s.agentRuleAction("cancel")
	if !reflect.DeepEqual(s.agents.rules, before) || s.agentFieldText("OSCApp") != "" {
		t.Fatal("cancel committed sampled rule or OSC app")
	}
	s.openAgentRules()
	for len(s.agents.rulesEditor.rules) > 0 {
		s.agentRuleAction("remove-rule")
	}
	e = s.agents.rulesEditor
	c.applyAgentRuleSample(agentPanelResult{rulesEditor: e, samplePane: *c.state.FocusedPane, diagnostic: &goagent.Diagnostic{Process: process}, oscApp: "antigravity"})
	if len(e.rules) != 1 || !reflect.DeepEqual(e.rules[0], want) {
		t.Fatal("empty draft was not filled")
	}
	s.agentRuleAction("apply")
	if s.agentFieldText("OSCApp") != "antigravity" {
		t.Fatalf("apply did not copy sampled OSC app, got %q", s.agentFieldText("OSCApp"))
	}
}

func TestAgentProfileSampleFillsRuleOSCAppAndDefaultName(t *testing.T) {
	c := NewWorkspaceClientWithConnection(nil, nil, goconfig.Default(), "")
	t.Cleanup(c.Close)
	c.openSettings()
	c.settings.agents.loaded = true
	c.settings.agentFields(goagent.Codex)
	c.agentSettingsAction("new")
	pane := uuid.New()
	c.state.FocusedPane = &pane
	process := goagent.Process{Name: "agy", Args: []string{"agy", "--dangerously-skip-permissions"}}
	c.applyAgentProfileSample(agentPanelResult{
		sampleProfile: true,
		samplePane:    pane,
		diagnostic:    &goagent.Diagnostic{Process: process},
		oscState:      "working",
		oscApp:        "antigravity",
	})
	if got := c.settings.agentFieldText("Name"); got != "agy" {
		t.Fatalf("default placeholder name not updated, got %q", got)
	}
	if got := c.settings.agentFieldText("OSCApp"); got != "antigravity" {
		t.Fatalf("OSCApp not filled, got %q", got)
	}
	want, _ := agentRuleForProcess(process)
	if len(c.settings.agents.rules) != 1 || !reflect.DeepEqual(c.settings.agents.rules[0], want) {
		t.Fatalf("rules not filled: %#v", c.settings.agents.rules)
	}
	// Sampling again must preserve a user-edited display name.
	c.settings.setAgentField("Name", "Agy")
	c.applyAgentProfileSample(agentPanelResult{
		sampleProfile: true,
		samplePane:    pane,
		diagnostic:    &goagent.Diagnostic{Process: process},
		oscState:      "done",
		oscApp:        "antigravity",
	})
	if got := c.settings.agentFieldText("Name"); got != "Agy" {
		t.Fatalf("custom display name overwritten: %q", got)
	}
}

func TestAgentRuleSampleFailurePaneChangeAndStaleReply(t *testing.T) {
	c := sampleClient(t)
	s := &c.settings
	e := s.agents.rulesEditor
	before := cloneAgentRules(e.rules)
	result := agentPanelResult{rulesEditor: e, samplePane: *c.state.FocusedPane, diagnostic: &goagent.Diagnostic{Process: goagent.Process{Name: "sampled"}}}
	result.err = errors.New("sampling failed")
	e.sampling = true
	c.applyAgentRuleSample(result)
	if e.sampling || e.message != "sampling failed" || !reflect.DeepEqual(e.rules, before) {
		t.Fatal("failed sample changed draft")
	}
	result.err = nil
	result.samplePane = uuid.New()
	c.applyAgentRuleSample(result)
	if !reflect.DeepEqual(e.rules, before) || e.message != "The focused pane changed; sample again" {
		t.Fatal("changed pane sample was applied")
	}
	result.samplePane = *c.state.FocusedPane
	s.closeAgentRules()
	s.openAgentRules()
	next := s.agents.rulesEditor
	s.agents.busy = true
	s.agents.result = make(chan agentPanelResult, 1)
	s.agents.result <- result
	c.pollAgentSettings()
	if s.agents.busy || next == e || !reflect.DeepEqual(next.rules, before) || next.message != "" {
		t.Fatal("late reply mutated new modal")
	}
}

func TestAgentRuleSampleRequiresConnectedPane(t *testing.T) {
	c := sampleClient(t)
	before := cloneAgentRules(c.settings.agents.rulesEditor.rules)
	c.sampleAgentRule()
	e := c.settings.agents.rulesEditor
	if e.sampling || c.settings.agents.busy || e.message != "A connected terminal pane is required" || !reflect.DeepEqual(e.rules, before) {
		t.Fatal("unavailable connection changed draft")
	}
}
