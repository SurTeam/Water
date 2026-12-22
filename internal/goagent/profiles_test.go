package goagent

import (
	"reflect"
	"testing"

	"github.com/google/uuid"
)

func TestProfilesOverrideInheritanceAndRecognition(t *testing.T) {
	cfg := Config{}
	base := Builtins()[0]
	base.Name = "My Claude"
	base.Enabled = false
	cfg.Put(base)
	if len(cfg.Overrides) != 1 || cfg.Overrides[0].Rules != nil {
		t.Fatal("untouched builtin rules must inherit")
	}
	p := Profile{ID: Kind(uuid.NewString()), Name: "My Node Agent", Enabled: true, Priority: 50, Color: "#72d6ab", OSC: DefaultOSC(), Interrupt: "sigint", Exit: "sigterm", Rules: []Rule{{All: []Condition{{"executable", "glob", "node*"}, {"path", "contains", "/my-agent/"}}}, {All: []Condition{{"executable", "exact", "python3"}, {"argument", "exact", "my_agent"}}}}}
	cfg.Put(p)
	registry, err := Compile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		process Process
		want    Kind
	}{
		{Process{Name: "node", Args: []string{"node", "/tools/my-agent/cli.js"}}, p.ID},
		{Process{Name: "node", Args: []string{"node", "/tools/other/cli.js"}}, ""},
		{Process{Name: "echo", Args: []string{"echo", "/tools/my-agent/cli.js"}}, ""},
		{Process{Name: "python3", Args: []string{"python3", "-m", "my_agent"}}, p.ID},
		{Process{Name: "claude"}, ""},
		{Process{Name: "codex"}, Codex},
	} {
		got := registry.Detect(tc.process)
		if tc.want == "" {
			if got != nil {
				t.Fatalf("unexpected match %#v", got)
			}
		} else if got == nil || got.Kind != tc.want {
			t.Fatalf("match %#v want %s", got, tc.want)
		}
	}
	// Multiple matching rules produce one candidate; high priority beats defaults.
	p.Rules = []Rule{{All: []Condition{{"name", "exact", "codex"}}}, {All: []Condition{{"executable", "exact", "codex"}}}}
	cfg.Put(p)
	registry, _ = Compile(cfg)
	d := registry.Diagnose(Process{Name: "codex"})
	if d.Selected.ID != p.ID || len(d.Matches) != 2 || d.Matches[0].Rule != 0 {
		t.Fatalf("diagnostic=%#v", d)
	}
	cfg.Remove(ClaudeCode)
	if !reflect.DeepEqual(Profiles(cfg)[0], Builtins()[0]) {
		t.Fatal("restore did not remove override")
	}
	cfg.Remove(p.ID)
	if len(cfg.Custom) != 0 {
		t.Fatal("custom removal failed")
	}
}

func TestParseConfigRejectsUnrelatedOrMisspelledFiles(t *testing.T) {
	for _, input := range []string{`null`, `[]`, `{"agents":{}}`, `{"customs":[]}`, `{} {}`, `{"overrides":[{"id":"codex","enabeld":false}]}`} {
		if _, err := ParseConfig([]byte(input)); err == nil {
			t.Fatalf("invalid config accepted: %s", input)
		}
	}
	if _, err := ParseConfig([]byte(`{"overrides":[],"custom":[]}`)); err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseConfig([]byte(`{"overrides":[{"id":"codex","osc_app":"my-codex"}],"custom":[{"id":"7d9854b7-5dc1-4423-971f-6d1c6031c103","name":"Agy","enabled":true,"osc_app":"antigravity","status_source":"osc","interrupt":"ctrl-c","exit":"sigterm","rules":[{"all":[{"field":"executable","op":"exact","value":"agy"}]}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	foundCodex, foundAgy := false, false
	for _, p := range Profiles(parsed) {
		if p.ID == Codex && p.OSCApp == "my-codex" {
			foundCodex = true
		}
		if p.Name == "Agy" && p.OSCApp == "antigravity" {
			foundAgy = true
		}
	}
	if !foundCodex || !foundAgy {
		t.Fatalf("osc_app did not round-trip: %#v", Profiles(parsed))
	}
}
