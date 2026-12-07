package goui

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/SurTeam/Water/internal/goagent"
	"github.com/google/uuid"
)

func isGenericAgentRuntime(execName string) bool {
	lower := strings.ToLower(execName)
	if strings.HasPrefix(lower, "python3.") || strings.HasPrefix(lower, "python2.") {
		return true
	}
	switch lower {
	case "node", "nodejs", "bun", "deno",
		"python", "python3", "ruby", "perl", "php", "lua",
		"java", "dotnet", "tsx", "ts-node",
		"sh", "bash", "zsh", "fish", "dash",
		"env", "npx", "pnpx", "bunx", "uv", "uvx", "pipx",
		"poetry", "npm", "pnpm", "yarn", "cargo", "go":
		return true
	}
	return false
}

func appendProcessToken(rule *goagent.Rule, token string) bool {
	if token == "" || len(token) > 512 || len(rule.All) >= 8 {
		return false
	}
	field := "argument"
	if strings.Contains(token, "/") {
		field = "path"
	}
	rule.All = append(rule.All, goagent.Condition{Field: field, Op: "exact", Value: token})
	return true
}

// Map sampled process data to a reusable recognition rule. Direct executables
// match on their executable basename so transient flags (such as --resume or
// --dangerously-skip-permissions) do not break future runs. Generic runtimes
// and launchers also include the identifying script, module, or subcommand.
func agentRuleForProcess(p goagent.Process) (goagent.Rule, error) {
	if p.Name == "" {
		return goagent.Rule{}, errors.New("No usable foreground process was sampled")
	}
	execName := filepath.Base(p.Name)
	rule := goagent.Rule{All: []goagent.Condition{{Field: "executable", Op: "exact", Value: execName}}}
	var rest []string
	if len(p.Args) > 1 {
		rest = p.Args[1:]
	}
	lower := strings.ToLower(execName)
	if isGenericAgentRuntime(execName) && len(rest) > 0 {
		switch {
		case lower == "env":
			for _, arg := range rest {
				if arg == "" || strings.HasPrefix(arg, "-") || strings.Contains(arg, "=") {
					continue
				}
				appendProcessToken(&rule, arg)
				break
			}
		case lower == "python" || lower == "python3" || strings.HasPrefix(lower, "python3.") || strings.HasPrefix(lower, "python2."):
			for i := 0; i < len(rest); i++ {
				arg := rest[i]
				if arg == "" {
					continue
				}
				if arg == "-m" && i+1 < len(rest) {
					if rest[i+1] != "" && len(rest[i+1]) <= 512 {
						rule.All = append(rule.All,
							goagent.Condition{Field: "argument", Op: "exact", Value: "-m"},
							goagent.Condition{Field: "argument", Op: "exact", Value: rest[i+1]},
						)
					}
					break
				}
				if arg == "-c" {
					break
				}
				if strings.HasPrefix(arg, "-") {
					continue
				}
				appendProcessToken(&rule, arg)
				break
			}
		case lower == "java":
			for i := 0; i < len(rest); i++ {
				arg := rest[i]
				if arg == "" {
					continue
				}
				if arg == "-jar" && i+1 < len(rest) {
					if rest[i+1] != "" && len(rest[i+1]) <= 512 {
						rule.All = append(rule.All, goagent.Condition{Field: "argument", Op: "exact", Value: "-jar"})
						appendProcessToken(&rule, rest[i+1])
					}
					break
				}
				if arg == "-cp" || arg == "-classpath" {
					i++
					continue
				}
				if strings.HasPrefix(arg, "-") {
					continue
				}
				appendProcessToken(&rule, arg)
				break
			}
		case lower == "npx" || lower == "pnpx" || lower == "bunx" || lower == "uvx" || lower == "pipx" ||
			lower == "uv" || lower == "npm" || lower == "pnpm" || lower == "yarn" || lower == "cargo" || lower == "go" || lower == "poetry":
			for i := 0; i < len(rest); i++ {
				arg := rest[i]
				if arg == "" || strings.HasPrefix(arg, "-") {
					continue
				}
				appendProcessToken(&rule, arg)
				if arg == "run" || arg == "exec" || arg == "x" || arg == "dlx" || arg == "tool" {
					for j := i + 1; j < len(rest); j++ {
						if rest[j] == "" || strings.HasPrefix(rest[j], "-") {
							continue
						}
						appendProcessToken(&rule, rest[j])
						break
					}
				}
				break
			}
		default:
			for _, arg := range rest {
				if arg == "" {
					continue
				}
				if arg == "-c" || arg == "-e" || arg == "--eval" {
					break
				}
				if strings.HasPrefix(arg, "-") {
					continue
				}
				appendProcessToken(&rule, arg)
				break
			}
		}
	}
	if err := validateAgentRules([]goagent.Rule{rule}); err != nil {
		return goagent.Rule{}, err
	}
	return rule, nil
}

func (c *WorkspaceClient) focusedPaneProgramStatus(pane uuid.UUID) (state, app string, reported bool) {
	c.mu.RLock()
	if c.state.FocusedPane == nil || *c.state.FocusedPane != pane {
		c.mu.RUnlock()
		return "", "", false
	}
	termID, ok := activeTerminalIDFromState(c.state)
	var term *terminalClient
	if ok {
		term = c.terminals[termID]
	}
	c.mu.RUnlock()
	if term == nil {
		return "", "", false
	}
	term.mu.RLock()
	emu := term.emu
	term.mu.RUnlock()
	if emu == nil {
		return "", "", false
	}
	return emu.ProgramStatus()
}

func (c *WorkspaceClient) sampleAgentRule() {
	s := &c.settings
	e := s.agents.rulesEditor
	if e == nil || e.sampling || s.agents.busy {
		return
	}
	c.mu.RLock()
	pane := uuid.Nil
	if c.state.FocusedPane != nil {
		pane = *c.state.FocusedPane
	}
	c.mu.RUnlock()
	if pane == uuid.Nil || c.session == nil {
		e.message = "A connected terminal pane is required"
		return
	}
	s.stageAgentRuleValue()
	e.sampling = true
	e.message = "Sampling current pane…"
	session := c.session
	oscState, oscApp, _ := c.focusedPaneProgramStatus(pane)
	c.agentWork(func() agentPanelResult {
		var out goagent.Diagnostic
		err := session.Dispatch(map[string]any{"type": "agents.test", "pane_id": pane}, &out)
		return agentPanelResult{rulesEditor: e, samplePane: pane, diagnostic: &out, oscState: oscState, oscApp: oscApp, err: err}
	})
}

func (c *WorkspaceClient) applyAgentRuleSample(result agentPanelResult) {
	s := &c.settings
	e := s.agents.rulesEditor
	if e == nil || e != result.rulesEditor {
		return
	}
	e.sampling = false
	c.mu.RLock()
	pane := uuid.Nil
	if c.state.FocusedPane != nil {
		pane = *c.state.FocusedPane
	}
	c.mu.RUnlock()
	if pane != result.samplePane {
		e.message = "The focused pane changed; sample again"
		return
	}
	if result.err != nil {
		e.message = result.err.Error()
		return
	}
	if result.diagnostic == nil {
		e.message = "No usable foreground process was sampled"
		return
	}
	rule, err := agentRuleForProcess(result.diagnostic.Process)
	if err != nil {
		e.message = err.Error()
		return
	}
	if len(e.rules) == 0 {
		e.rules = []goagent.Rule{rule}
		e.rule = 0
	} else {
		e.rules[e.rule] = rule
	}
	e.condition = 0
	oscApp := result.oscApp
	if oscApp == "" {
		_, oscApp, _ = c.focusedPaneProgramStatus(pane)
	}
	e.sampledOSCApp = oscApp
	if oscApp != "" {
		e.message = fmt.Sprintf(c.tr("Filled from current pane: %s (OSC 7501 app: %s). Review before applying."), result.diagnostic.Process.Name, oscApp)
	} else {
		e.message = fmt.Sprintf(c.tr("Filled from current pane: %s. Review before applying."), result.diagnostic.Process.Name)
	}
	s.loadAgentRuleValue()
}

func (c *WorkspaceClient) sampleAgentProfile() {
	s := &c.settings
	a := &s.agents
	if !a.loaded || a.busy || a.selected == "" {
		return
	}
	c.mu.RLock()
	pane := uuid.Nil
	if c.state.FocusedPane != nil {
		pane = *c.state.FocusedPane
	}
	c.mu.RUnlock()
	if pane == uuid.Nil || c.session == nil {
		a.message = "A connected terminal pane is required"
		return
	}
	session := c.session
	oscState, oscApp, _ := c.focusedPaneProgramStatus(pane)
	c.agentWork(func() agentPanelResult {
		var out goagent.Diagnostic
		err := session.Dispatch(map[string]any{"type": "agents.test", "pane_id": pane}, &out)
		return agentPanelResult{sampleProfile: true, samplePane: pane, diagnostic: &out, oscState: oscState, oscApp: oscApp, err: err}
	})
}

func (c *WorkspaceClient) applyAgentProfileSample(result agentPanelResult) {
	s := &c.settings
	a := &s.agents
	c.mu.RLock()
	pane := uuid.Nil
	if c.state.FocusedPane != nil {
		pane = *c.state.FocusedPane
	}
	c.mu.RUnlock()
	if pane != result.samplePane {
		a.message = "The focused pane changed; sample again"
		return
	}
	if result.err != nil {
		a.message = result.err.Error()
		return
	}
	if result.diagnostic == nil {
		a.message = "No usable foreground process was sampled"
		return
	}
	rule, err := agentRuleForProcess(result.diagnostic.Process)
	if err != nil {
		a.message = err.Error()
		return
	}
	if len(a.rules) == 0 {
		a.rules = []goagent.Rule{rule}
	} else {
		a.rules[0] = rule
	}
	oscState, oscApp := result.oscState, result.oscApp
	if oscApp == "" {
		if liveState, liveApp, ok := c.focusedPaneProgramStatus(pane); ok {
			oscState, oscApp = liveState, liveApp
		}
	}
	if oscApp != "" {
		s.setAgentField("OSCApp", oscApp)
	}
	if name := s.agentFieldText("Name"); name == "" || name == "My Agent" {
		s.setAgentField("Name", filepath.Base(result.diagnostic.Process.Name))
	}
	a.diagnostic = result.diagnostic
	a.diagnosticOSCState = oscState
	a.diagnosticOSCApp = oscApp
	if oscApp != "" {
		a.message = fmt.Sprintf(c.tr("Filled from current pane: %s (OSC 7501 app: %s). Changes are not saved."), result.diagnostic.Process.Name, oscApp)
	} else {
		a.message = fmt.Sprintf(c.tr("Filled from current pane: %s. Changes are not saved."), result.diagnostic.Process.Name)
	}
}
