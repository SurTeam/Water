package goui

import (
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"

	"github.com/SurTeam/Water/internal/goagent"
	"github.com/google/uuid"
)

type agentPanelResult struct {
	revision      uint64
	instance      uuid.UUID
	config        *goagent.Config
	diagnostic    *goagent.Diagnostic
	rulesEditor   *agentRulesEditor
	sampleProfile bool
	samplePane    uuid.UUID
	oscState      string
	oscApp        string
	message       string
	err           error
}
type agentPanel struct {
	revision           uint64
	instance           uuid.UUID
	config, initial    goagent.Config
	selected           goagent.Kind
	loaded, busy       bool
	result             chan agentPanelResult
	message            string
	diagnostic         *goagent.Diagnostic
	diagnosticOSCState string
	diagnosticOSCApp   string
	page               int
	pageSize           int
	rulesEditor        *agentRulesEditor
	rules              []goagent.Rule
}

// agentListPage clamps the list viewport independently of the editor selection.
func (a *agentPanel) agentListPage(rows int) (start, end int) {
	a.pageSize = max(1, rows)
	count := len(goagent.Profiles(a.config))
	a.page = min(max(0, a.page), max(0, (count-1)/a.pageSize))
	start = a.page * a.pageSize
	return start, min(count, start+a.pageSize)
}

func (a *agentPanel) showAgentPage(id goagent.Kind) {
	for i, p := range goagent.Profiles(a.config) {
		if p.ID == id {
			a.page = i / max(1, a.pageSize)
			return
		}
	}
}

func agentMetadata(raw map[string]any) (*goagent.Profile, *goagent.Process) {
	var profile *goagent.Profile
	var run *goagent.Process
	if value := raw["profile"]; value != nil {
		data, _ := json.Marshal(value)
		_ = json.Unmarshal(data, &profile)
	}
	if value := raw["run"]; value != nil {
		data, _ := json.Marshal(value)
		_ = json.Unmarshal(data, &run)
	}
	return profile, run
}
func agentMappedStatus(profile *goagent.Profile, state int) string {
	if profile != nil && len(profile.OSC) == 5 && state >= 0 && state < 5 {
		return profile.OSC[state]
	}
	return agentProgressStatus(state)
}
func (s *settingsPanel) agentProfile() (goagent.Profile, error) {
	var p goagent.Profile
	for _, candidate := range goagent.Profiles(s.agents.config) {
		if candidate.ID == s.agents.selected {
			p = candidate
			break
		}
	}
	if p.ID == "" {
		return p, errors.New("select an Agent")
	}
	p.Rules = cloneAgentRules(s.agents.rules)
	for _, f := range s.fields {
		if f.group != "Agents" {
			continue
		}
		value := strings.TrimSpace(f.editor.Text())
		switch f.name {
		case "Name":
			p.Name = value
		case "Enabled":
			p.Enabled = f.toggle.Value
		case "Priority":
			n, err := strconv.Atoi(value)
			if err != nil {
				return p, errors.New("priority must be an integer")
			}
			p.Priority = n
		case "Color":
			p.Color = value
		case "StatusSource":
			p.StatusSource = value
		case "OSCApp":
			p.OSCApp = value
		case "OSC":
			if value == "" {
				p.OSC = goagent.DefaultOSC()
			} else {
				p.OSC = strings.Split(value, ",")
				for i := range p.OSC {
					p.OSC[i] = strings.TrimSpace(p.OSC[i])
				}
			}
		case "PreserveClear":
			p.ScrollbackOnClearScreen = f.toggle.Value
		case "LongRunSeconds":
			n, err := strconv.Atoi(value)
			if err != nil {
				return p, errors.New("long-run threshold must be an integer")
			}
			p.LongRunSeconds = n
		}
	}
	return p, goagent.Validate(p)
}
func (s *settingsPanel) agentDirty() bool {
	if !s.agents.loaded {
		return false
	}
	cfg := goagent.Clone(s.agents.config)
	if s.agents.selected != "" {
		p, err := s.agentProfile()
		if err != nil {
			return true
		}
		cfg.Put(p)
	}
	// Empty builtin overrides have no semantic difference.
	return !reflect.DeepEqual(goagent.Profiles(cfg), goagent.Profiles(s.agents.initial))
}
func (s *settingsPanel) stageAgent() error {
	if s.agents.selected == "" {
		return nil
	}
	p, err := s.agentProfile()
	if err == nil {
		s.agents.config.Put(p)
	}
	return err
}
func (s *settingsPanel) setAgentField(name, value string) {
	for i := range s.fields {
		f := &s.fields[i]
		if f.group == "Agents" && f.name == name {
			f.editor.SetText(value)
			return
		}
	}
}

func (s *settingsPanel) agentFieldText(name string) string {
	for i := range s.fields {
		f := &s.fields[i]
		if f.group == "Agents" && f.name == name {
			return strings.TrimSpace(f.editor.Text())
		}
	}
	return ""
}

func (s *settingsPanel) agentFields(id goagent.Kind) {
	fields := s.fields[:0]
	for _, f := range s.fields {
		if f.group != "Agents" {
			fields = append(fields, f)
		}
	}
	s.fields = fields
	s.agents.selected = id
	s.focus = -1
	var p goagent.Profile
	for _, a := range goagent.Profiles(s.agents.config) {
		if a.ID == id {
			p = a
			break
		}
	}
	if p.ID == "" {
		return
	}
	s.agents.rules = cloneAgentRules(p.Rules)
	values := []struct {
		name, label, value string
		boolean            bool
		checked            bool
	}{
		{"Name", "Display name", p.Name, false, false},
		{"Enabled", "Enabled", "", true, p.Enabled},
		{"Priority", "Recognition priority", strconv.Itoa(p.Priority), false, false},
		{"Color", "Color (#RRGGBB or inherit)", p.Color, false, false},
		{"Rules", "Recognition rules", "", false, false},
		{"StatusSource", "Status source", p.StatusSource, false, false},
		{"OSCApp", "OSC 7501 app ID", p.OSCApp, false, false},
		{"OSC", "OSC states 0,1,2,3,4", strings.Join(p.OSC, ","), false, false},
		{"PreserveClear", "Keep history on clear", "", true, p.ScrollbackOnClearScreen},
		{"LongRunSeconds", "Long-run seconds (0 = global)", strconv.Itoa(p.LongRunSeconds), false, false},
	}
	for _, value := range values {
		f := settingsField{group: "Agents", name: value.name, label: value.label, kind: reflect.String}
		f.editor.SingleLine = true
		f.editor.SetText(value.value)
		if value.boolean {
			f.kind = reflect.Bool
			f.toggle.Value = value.checked
		}
		s.fields = append(s.fields, f)
	}
}
func (c *WorkspaceClient) agentWork(work func() agentPanelResult) {
	a := &c.settings.agents
	if a.busy {
		return
	}
	a.busy = true
	a.message = "Working…"
	result := make(chan agentPanelResult, 1)
	a.result = result
	go func() {
		result <- work()
		if c.invalidate != nil {
			c.invalidate()
		}
	}()
}
func (c *WorkspaceClient) loadAgentSettings() {
	if c.settings.agents.loaded || c.settings.agents.busy {
		return
	}
	c.agentWork(func() agentPanelResult {
		if c.session == nil {
			return agentPanelResult{err: errors.New("Agent settings require a connected server")}
		}
		var out struct {
			Config   goagent.Config `json:"config"`
			Revision uint64         `json:"revision"`
			Instance uuid.UUID      `json:"instance_id"`
		}
		err := c.session.Dispatch(map[string]any{"type": "agents.inspect"}, &out)
		return agentPanelResult{config: &out.Config, revision: out.Revision, instance: out.Instance, err: err}
	})
}
func (c *WorkspaceClient) pollAgentSettings() {
	a := &c.settings.agents
	if a.result == nil {
		return
	}
	select {
	case result := <-a.result:
		a.result = nil
		a.busy = false
		if result.rulesEditor != nil {
			a.message = ""
			c.applyAgentRuleSample(result)
			return
		}
		if result.sampleProfile {
			c.applyAgentProfileSample(result)
			return
		}
		if result.err != nil {
			a.message = result.err.Error()
			return
		}
		if result.config != nil {
			a.revision, a.instance = result.revision, result.instance
			a.config = goagent.Clone(*result.config)
			a.initial = goagent.Clone(a.config)
			a.loaded = true
			id := a.selected
			if id == "" {
				id = goagent.Profiles(a.config)[0].ID
			}
			c.settings.agentFields(id)
		}
		if result.diagnostic != nil {
			a.diagnostic = result.diagnostic
			a.diagnosticOSCState = result.oscState
			a.diagnosticOSCApp = result.oscApp
		}
		a.message = result.message
	default:
	}
}
func (c *WorkspaceClient) agentSettingsAction(action string) {
	s := &c.settings
	a := &s.agents
	if a.busy {
		return
	}
	if action == "reload" {
		if s.agentDirty() {
			a.message = "Save or discard changes before reloading"
			return
		}
		a.loaded = false
		c.loadAgentSettings()
		return
	}
	if !a.loaded {
		c.loadAgentSettings()
		return
	}
	if action == "previous" || action == "next" {
		if action == "previous" {
			a.page--
		} else {
			a.page++
		}
		a.agentListPage(a.pageSize)
		return
	}
	if action == "restore" && !goagent.IsBuiltin(a.selected) {
		a.message = "Custom Agents do not have builtin defaults"
		return
	}
	if action == "restore" || action == "delete" {
		if action == "delete" && goagent.IsBuiltin(a.selected) {
			a.message = "Disable a builtin Agent, or restore its defaults"
			return
		}
		id := a.selected
		a.config.Remove(id)
		if action == "delete" {
			id = goagent.Profiles(a.config)[0].ID
		}
		s.agentFields(id)
		a.message = "Changes are not saved"
		return
	}
	if err := s.stageAgent(); err != nil {
		a.message = err.Error()
		return
	}
	switch {
	case strings.HasPrefix(action, "select:"):
		s.agentFields(goagent.Kind(strings.TrimPrefix(action, "select:")))
	case action == "new" || action == "duplicate":
		p := goagent.Profile{Name: "My Agent", Enabled: true, OSC: goagent.DefaultOSC(), StatusSource: "auto", Interrupt: "ctrl-c", Exit: "sigterm", ScrollbackOnClearScreen: true, Rules: []goagent.Rule{{All: []goagent.Condition{{Field: "executable", Op: "exact", Value: "my-agent"}}}}}
		if action == "duplicate" {
			var err error
			p, err = s.agentProfile()
			if err != nil {
				a.message = err.Error()
				return
			}
			p.Name += " copy"
		}
		p.ID = goagent.Kind(uuid.NewString())
		a.config.Put(p)
		s.agentFields(p.ID)
		a.showAgentPage(p.ID)
		a.message = "Changes are not saved"
	case action == "save":
		cfg := goagent.Clone(a.config)
		revision, instance := a.revision, a.instance
		c.agentWork(func() agentPanelResult {
			var out struct {
				Config   goagent.Config `json:"config"`
				Revision uint64         `json:"revision"`
				Instance uuid.UUID      `json:"instance_id"`
			}
			err := c.session.Dispatch(map[string]any{"type": "agents.configure", "config": cfg, "expected_revision": revision, "expected_instance": instance}, &out)
			return agentPanelResult{config: &out.Config, revision: out.Revision, instance: out.Instance, message: "Agent settings saved", err: err}
		})
	case action == "sample":
		c.sampleAgentProfile()
	case action == "test":
		cfg := goagent.Clone(a.config)
		c.mu.RLock()
		pane := c.state.FocusedPane
		c.mu.RUnlock()
		var oscState, oscApp string
		if pane != nil {
			oscState, oscApp, _ = c.focusedPaneProgramStatus(*pane)
		}
		c.agentWork(func() agentPanelResult {
			var out goagent.Diagnostic
			err := c.session.Dispatch(map[string]any{"type": "agents.test", "config": cfg, "pane_id": pane}, &out)
			message := "No recognition rule matched"
			if out.Selected != nil {
				message = "Matched: " + out.Selected.Name
			}
			return agentPanelResult{diagnostic: &out, oscState: oscState, oscApp: oscApp, message: message, err: err}
		})
	}
}

// A status belongs to the emitting application, not another program in the pane.
// An explicit profile osc_app identity takes precedence and decouples the
// display name from the OSC 7501 app value. Otherwise built-in agents match
// their fixed app identity, and custom profiles (UUID kind) fall back to
// matching the normalized app against the profile's display name.
func agentProgramStatusApp(kind, name, oscApp, app string) bool {
	if app == "" {
		return false
	}
	if oscApp != "" {
		return strings.EqualFold(app, oscApp)
	}
	switch goagent.Kind(kind) {
	case goagent.Pi:
		return app == "pi"
	case goagent.Codex:
		return app == "codex"
	case goagent.OpenCode:
		return app == "opencode"
	case goagent.ClaudeCode:
		return app == "claude" || app == "claude-code"
	default:
		if app == kind {
			return true
		}
		// A custom profile's kind is a UUID, so also accept a report whose
		// app identity is embedded in the profile's display name (e.g.
		// app=firstrule for a profile named "FirstRule Go").
		return len(app) >= 4 && strings.Contains(normalizeAgentIdentity(name), normalizeAgentIdentity(app))
	}
}

// normalizeAgentIdentity reduces an app or profile name to its letters and
// digits so that display names like "FirstRule Go" line up with the bare
// app identity "firstrule" that a program reports.
func normalizeAgentIdentity(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(value) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func agentProgramStatus(state string) string {
	switch state {
	case "idle":
		return "Idle"
	case "working":
		return "Running"
	case "blocked":
		return "Paused"
	case "done":
		return "Completed"
	case "error":
		return "Error"
	}
	return "Unknown"
}
