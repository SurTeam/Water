package goui

import (
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goagent"
	"github.com/SurTeam/Water/internal/goclient"
	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/SurTeam/Water/internal/govt"
	"github.com/google/uuid"
)

type recordingNotifications struct {
	nativePlatform
	messages []string
	targets  []notificationTarget
	shows    []bool
}

func (p *recordingNotifications) Notify(title, body string, target notificationTarget) {
	p.messages = append(p.messages, title+": "+body)
	p.targets = append(p.targets, target)
}

func (p *recordingNotifications) Show(activate bool) {
	p.shows = append(p.shows, activate)
}

func TestSidebarModesKeepAllAgentPaneAndConnectionTargets(t *testing.T) {
	for _, mode := range []string{"workspace", "split"} {
		t.Run(mode, func(t *testing.T) {
			cfg := goconfig.Default()
			cfg.UI.SidebarAgentMode = mode
			cfg.UI.SidebarAgentRowWidth = .3
			manager := NewMultiWorkspaceClient(nil)
			defer manager.Close()
			view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
			model := gomodel.New()
			workspace := model.CreateWorkspace("workspace")
			_, pane, err := model.CreateTab(workspace, "agent", true)
			if err != nil {
				t.Fatal(err)
			}
			terminal := uuid.New()
			if err := model.InstallTerminal(pane, gomodel.TerminalMeta{TerminalID: terminal, ProcessName: "zsh"}); err != nil {
				t.Fatal(err)
			}
			model.SetTerminalForeground(terminal, "codex")
			view.state = model.Dump()
			connection := uuid.New()
			if err := manager.AddConnection(ConnectionEntry{ID: connection, Kind: "local"}, view, nil, true); err != nil {
				t.Fatal(err)
			}
			window := &EbitengineWindow{multi: manager, scale: 1, views: map[*WorkspaceClient]*nativeView{}}
			window.drawSidebar(view, nil, image.Rect(0, 0, 240, 800), color.NRGBA{})
			agents := 0
			for _, hit := range view.hitRegions {
				if hit.Kind == hitAgent {
					agents++
					if hit.ID != pane || hit.Rect.Empty() {
						t.Fatalf("invalid pane hit: %#v", hit)
					}
					if mode == "split" && hit.Rect.Min.Y < window.view(view).agentShelfRect.Min.Y {
						t.Fatal("agent shelf not in lower half")
					}
					if mode == "split" && hit.Rect.Dx() != window.view(view).agentShelfRect.Dx() {
						t.Fatal("concentrated agents must use the entire shelf width")
					}
				}
			}
			if agents != 1 {
				t.Fatalf("agent hits=%d", agents)
			}
		})
	}
}

func TestSidebarAgentOSCTitlesAndStatuses(t *testing.T) {
	c := NewWorkspaceClientWithConnection(nil, nil, goconfig.Default(), "")
	id, pane, workspace := uuid.New(), uuid.New(), uuid.New()
	emu := govt.New(80, 24, 10)
	defer emu.Close()
	c.terminals[id] = &terminalClient{id: id, emu: emu}
	raw := map[string]any{"kind": "codex", "label": "Codex", "terminal_id": id, "pane_id": pane, "workspace_id": workspace, "status": "running"}
	state := gomodel.StateDump{Workspaces: []gomodel.WorkspaceDump{{ID: workspace, Title: "Remote project"}}, Agents: []any{nil, raw}}
	check := func(title, source, status string) {
		t.Helper()
		a := c.sidebarAgents(state)[0]
		if a.label != title || a.titleSource != source || a.status != status || a.workspaceName != "Remote project" {
			t.Fatalf("unexpected sidebar agent: %#v", a)
		}
	}
	check("Codex", "kind", "Running")
	emu.Write([]byte("\x1b]2;修复侧栏"))
	check("Codex", "kind", "Running")
	emu.Write([]byte("\x1b\\"))
	check("修复侧栏", "osc", "Running")
	emu.WriteReplay([]byte("\x1b]0;Restored session\x07"))
	check("Restored session", "osc", "Running")
	raw["custom_label"] = "Pinned name"
	check("Pinned name", "custom", "Running")
	emu.Write([]byte("\x1b]9;4;4\x07"))
	check("Pinned name", "custom", "Paused")
	emu.Write([]byte("\x1b]9;4;2;50\x07"))
	check("Pinned name", "custom", "Error")
	emu.Write([]byte("\x1b]9;4;0\x07"))
	check("Pinned name", "custom", "Idle")
	emu.Write([]byte("\x1b]9;4;3\x07"))
	check("Pinned name", "custom", "Running")
	delete(raw, "custom_label")
	raw["status"] = map[string]any{"exited": map[string]any{"code": 0}}
	check("Restored session", "osc", "Completed")
	emu.Write([]byte("\x1b]2;\x07"))
	check("Codex", "kind", "Completed")
}

func TestAgentStatusIconBoundsUseFixedColumnWidth(t *testing.T) {
	row := image.Rect(10, 4, 110, 28)
	for _, pad := range []int{2, 8, 12} {
		bounds := agentStatusIconBounds(row, pad, 16)
		if bounds.Dx() != 16 || bounds.Min.X != row.Min.X+pad {
			t.Fatalf("icon bounds=%v", bounds)
		}
	}
}

func TestAgentProgressNotificationsDistinguishAttentionCompletionAndErrors(t *testing.T) {
	cfg := goconfig.Default()
	cfg.UI.SystemNotifications = true
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()
	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	connection, workspace, tab, pane, terminal := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	emu := govt.New(80, 24, 10)
	defer func() {
		delete(view.terminals, terminal)
		emu.Close()
	}()
	view.terminals[terminal] = &terminalClient{id: terminal, emu: emu}
	view.state.Agents = []any{map[string]any{"kind": "codex", "label": "Codex", "workspace_id": workspace, "tab_id": tab, "pane_id": pane, "terminal_id": terminal, "status": "running"}}
	if err := manager.AddConnection(ConnectionEntry{ID: connection, Kind: "remote", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}
	platform := &recordingNotifications{}
	window := &EbitengineWindow{multi: manager, platform: platform}
	emu.WriteReplay([]byte("\x1b]9;4;4\x07"))
	window.processNotifications(view)
	if len(platform.messages) != 0 {
		t.Fatal("initial replay notified")
	}
	transitions := []struct{ osc, message string }{
		{"3", ""},
		{"0", "Water: Agent completed: Codex"},
		{"4", "Water: Agent paused; it may need your attention: Codex"},
		{"2", "Water: Agent reported an error: Codex"},
	}
	wantTarget := notificationTarget{Connection: connection, Workspace: workspace, Tab: tab, Pane: pane}
	for _, transition := range transitions {
		emu.Write([]byte("\x1b]9;4;" + transition.osc + "\x07"))
		window.processNotifications(view)
		window.processNotifications(view)
		if transition.message == "" {
			if len(platform.messages) != 0 {
				t.Fatalf("running transition notified: %v", platform.messages)
			}
			continue
		}
		if len(platform.messages) == 0 || platform.messages[len(platform.messages)-1] != transition.message {
			t.Fatalf("transition %s notifications=%v", transition.osc, platform.messages)
		}
		if got := platform.targets[len(platform.targets)-1]; got != wantTarget {
			t.Fatalf("transition %s target=%+v want %+v", transition.osc, got, wantTarget)
		}
	}
	manager.markDisconnected(connection)
	window.processNotifications(view)
	before := len(platform.messages)
	emu.WriteReplay([]byte("\x1b]9;4;0\x07"))
	window.processNotifications(view)
	if len(platform.messages) != before {
		t.Fatal("offline replay emitted agent notification")
	}
	manager.mu.Lock()
	manager.connections[connection].entry.Status = "connected"
	manager.mu.Unlock()
	window.processNotifications(view)
	if len(platform.messages) != before+1 || platform.messages[before] != "Water: Remote connection restored." {
		t.Fatalf("reconnect emitted false agent transition: %v", platform.messages)
	}
}

func TestAgentInteractionOSCNotifications(t *testing.T) {
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()
	view := NewWorkspaceClientWithConnection(nil, nil, goconfig.Default(), "")
	terminal, pane := uuid.New(), uuid.New()
	emu := govt.New(80, 24, 10)
	defer func() { delete(view.terminals, terminal); emu.Close() }()
	view.terminals[terminal] = &terminalClient{id: terminal, emu: emu}
	view.state.Agents = []any{map[string]any{"kind": "pi", "label": "Pi", "pane_id": pane, "terminal_id": terminal, "status": "running"}}
	if err := manager.AddConnection(ConnectionEntry{ID: uuid.New(), Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}
	platform := &recordingNotifications{}
	window := &EbitengineWindow{multi: manager, platform: platform}
	window.processNotifications(view)
	emu.Write([]byte("\x1b]7501;state=blocked:app=codex:kind=question\x1b\\"))
	window.processNotifications(view)
	if len(platform.messages) != 0 {
		t.Fatalf("wrong Agent notified: %v", platform.messages)
	}
	for i, kind := range []string{"permission", "question"} {
		emu.Write([]byte("\x1b]7501;state=working:app=pi\x1b\\"))
		window.processNotifications(view)
		emu.Write([]byte("\x1b]7501;state=blocked:app=pi:kind=" + kind + "\x1b\\"))
		window.processNotifications(view)
		window.processNotifications(view)
		if len(platform.messages) != i+1 || platform.messages[i] != "Water: Agent paused; it may need your attention: Pi" {
			t.Fatalf("%s: %v", kind, platform.messages)
		}
	}
}

func TestBusyParserDoesNotRenotifyCompletedOSC(t *testing.T) {
	cfg := goconfig.Default()
	cfg.UI.SystemNotifications = true
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()
	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	terminal, pane := uuid.New(), uuid.New()
	emu := govt.New(80, 24, 10)
	defer func() { delete(view.terminals, terminal); emu.Close() }()
	term := &terminalClient{id: terminal, emu: emu}
	view.terminals[terminal] = term
	profile := goagent.Profile{ID: "dca47dd0-98de-4d59-ad40-bb6c498fc4a0", Name: "FirstRule Go", Enabled: true, StatusSource: "osc"}
	view.state.Agents = []any{map[string]any{"kind": profile.ID, "label": profile.Name, "pane_id": pane, "terminal_id": terminal, "status": "running", "profile": &profile}}
	if err := manager.AddConnection(ConnectionEntry{ID: uuid.New(), Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}
	platform := &recordingNotifications{}
	window := &EbitengineWindow{multi: manager, platform: platform}
	window.processNotifications(view)
	emu.Write([]byte("\x1b]7501;state=working:app=firstrule\x1b\\"))
	window.processNotifications(view)
	emu.Write([]byte("\x1b]7501;state=done:app=firstrule\x1b\\"))
	window.processNotifications(view)
	if len(platform.messages) != 1 || platform.messages[0] != "Water: Agent completed: FirstRule Go" {
		t.Fatalf("expected one completion notify, got %v", platform.messages)
	}
	term.parseMu.Lock()
	window.processNotifications(view)
	window.processNotifications(view)
	term.parseMu.Unlock()
	window.processNotifications(view)
	if len(platform.messages) != 1 {
		t.Fatalf("scroll/busy parser re-notified completion: %v", platform.messages)
	}
}

func TestSidebarFooterIndependentHeights(t *testing.T) {
	cfg := goconfig.Default()
	cfg.UI.SidebarRemoteButtonHeight, cfg.UI.SidebarWorkspaceButtonHeight = 40, 22
	cfg.UI.SidebarRemoteButtonFontSize, cfg.UI.SidebarWorkspaceButtonFontSize = 18, 9
	cfg.UI.AgentLongRunNotificationSeconds, cfg.UI.ShellLongRunNotificationSeconds = 1, 3
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()
	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	window := &EbitengineWindow{multi: manager, scale: 2, views: map[*WorkspaceClient]*nativeView{}}
	window.drawSidebar(view, nil, image.Rect(0, 0, 480, 1000), color.NRGBA{})
	var remote, workspace image.Rectangle
	for _, h := range view.hitRegions {
		if h.Kind == hitNewRemote {
			remote = h.Rect
		}
		if h.Kind == hitNewWorkspace {
			workspace = h.Rect
		}
	}
	if remote.Dy() != 80 || workspace.Dy() != 44 || workspace.Min.Y-remote.Max.Y != 16 || window.view(view).sidebarRect.Max.Y >= remote.Min.Y {
		t.Fatalf("footer dimensions or list overlap: %v %v", remote, workspace)
	}
	view.openSettings()
	parsed, err := view.settings.parse()
	if err != nil || parsed.UI.SidebarRemoteButtonFontSize != 18 || parsed.UI.SidebarWorkspaceButtonFontSize != 9 || parsed.UI.AgentLongRunNotificationSeconds != 1 || parsed.UI.ShellLongRunNotificationSeconds != 3 || !parsed.UI.SystemNotifications {
		t.Fatalf("settings lost values: %v", err)
	}
}

func TestAgentStartNotificationIsEmittedOnceAfterBaseline(t *testing.T) {
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()
	view := NewWorkspaceClientWithConnection(nil, nil, goconfig.Default(), "")
	connection := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: connection, Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}
	platform := &recordingNotifications{}
	window := &EbitengineWindow{multi: manager, platform: platform}
	window.processNotificationsAt(view, false, time.Unix(300, 0))
	if len(platform.messages) != 0 {
		t.Fatalf("initial baseline notified: %v", platform.messages)
	}
	view.state.Agents = []any{map[string]any{"kind": "codex", "label": "Codex", "pane_id": uuid.New(), "status": "running"}}
	window.processNotificationsAt(view, false, time.Unix(301, 0))
	window.processNotificationsAt(view, false, time.Unix(302, 0))
	if len(platform.messages) != 1 || platform.messages[0] != "Water: Agent started: Codex" {
		t.Fatalf("Agent start notifications=%v", platform.messages)
	}
}

func TestAgentLongRunDoesNotNotify(t *testing.T) {
	cfg := goconfig.Default()
	cfg.UI.AgentLongRunNotificationSeconds = 3
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()
	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	connection, pane := uuid.New(), uuid.New()
	otherPane := uuid.New()
	view.state.Agents = []any{map[string]any{"kind": "codex", "label": "Codex", "pane_id": pane, "status": "running"}}
	view.state.FocusedPane = &pane
	if err := manager.AddConnection(ConnectionEntry{ID: connection, Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}
	platform := &recordingNotifications{}
	window := &EbitengineWindow{multi: manager, platform: platform}
	start := time.Unix(100, 0)
	window.processNotificationsAt(view, false, start)
	window.processNotificationsAt(view, false, start.Add(3*time.Second-time.Nanosecond))
	if len(platform.messages) != 0 {
		t.Fatalf("Agent notified before threshold: %v", platform.messages)
	}
	window.processNotificationsAt(view, true, start.Add(4*time.Second))
	if len(platform.messages) != 0 {
		t.Fatalf("focused window notified for Agent: %v", platform.messages)
	}
	window.processNotificationsAt(view, false, start.Add(5*time.Second))
	if len(platform.messages) != 0 {
		t.Fatalf("focused Agent pane notified: %v", platform.messages)
	}
	view.state.FocusedPane = &otherPane
	window.processNotificationsAt(view, false, start.Add(6*time.Second))
	window.processNotificationsAt(view, false, start.Add(7*time.Second))
	if len(platform.messages) != 0 {
		t.Fatalf("Agent long-run notifications=%v", platform.messages)
	}
}

func TestBackgroundShellCommandNotificationRequiresUnfocusedPaneAndWindow(t *testing.T) {
	cfg := goconfig.Default()
	cfg.UI.ShellLongRunNotificationSeconds = 1
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()
	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	connection, workspace, tab, pane, terminal := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	focused := uuid.New()
	tree, err := json.Marshal(map[string]any{
		"type": "leaf", "pane_id": pane,
		"terminal": map[string]any{"summary": map[string]any{"terminal_id": terminal, "process": "running", "process_name": "sleep"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	view.state = gomodel.StateDump{
		Workspaces:  []gomodel.WorkspaceDump{{ID: workspace, Title: "test", Tabs: []gomodel.TabDump{{ID: tab, Tree: tree}}}},
		FocusedPane: &focused,
	}
	if err := manager.AddConnection(ConnectionEntry{ID: connection, Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}
	platform := &recordingNotifications{}
	window := &EbitengineWindow{multi: manager, platform: platform}
	start := time.Unix(200, 0)
	window.processNotificationsAt(view, false, start)
	window.processNotificationsAt(view, true, start.Add(2*time.Second))
	if len(platform.messages) != 0 {
		t.Fatalf("focused window notified for shell command: %v", platform.messages)
	}
	view.state.FocusedPane = &pane
	window.processNotificationsAt(view, false, start.Add(3*time.Second))
	if len(platform.messages) != 0 {
		t.Fatalf("focused pane notified for shell command: %v", platform.messages)
	}
	view.state.FocusedPane = &focused
	window.processNotificationsAt(view, false, start.Add(4*time.Second))
	// The command has been running past the threshold, but the shell's
	// foreground state has not changed since the run started, so no
	// notification is emitted yet.
	window.processNotificationsAt(view, false, start.Add(5*time.Second))
	if len(platform.messages) != 0 {
		t.Fatalf("long-running but unchanged command notified: %v", platform.messages)
	}
	// The shell state changes: the long command finishes and the interactive
	// shell prompt returns (the foreground command disappears from the list)
	// after the run had already aged past the threshold: this is when the
	// notification fires.
	treePrompt, err := json.Marshal(map[string]any{
		"type": "leaf", "pane_id": pane,
		"terminal": map[string]any{"summary": map[string]any{"terminal_id": terminal, "process": "running", "process_name": "bash"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	view.state.Workspaces[0].Tabs[0].Tree = treePrompt
	window.processNotificationsAt(view, false, start.Add(6*time.Second))
	if len(platform.messages) != 1 || platform.messages[0] != "Water: Long-running command: sleep" {
		t.Fatalf("shell state change notifications=%v", platform.messages)
	}
	wantTarget := notificationTarget{Connection: connection, Workspace: workspace, Tab: tab, Pane: pane}
	if len(platform.targets) != 1 || platform.targets[0] != wantTarget {
		t.Fatalf("shell state change target=%+v want %+v", platform.targets, wantTarget)
	}
}

func TestNotificationsBaselineDeduplicateAndHonorSetting(t *testing.T) {
	cfg := goconfig.Default()
	cfg.UI.SystemNotifications = true
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()
	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	connection, pane := uuid.New(), uuid.New()
	view.state.Agents = []any{map[string]any{"kind": "codex", "label": "Codex", "pane_id": pane, "status": "running"}}
	if err := manager.AddConnection(ConnectionEntry{ID: connection, Kind: "remote", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}
	platform := &recordingNotifications{}
	window := &EbitengineWindow{multi: manager, platform: platform}
	window.processNotifications(view)
	if len(platform.messages) != 0 {
		t.Fatal("initial snapshot notified")
	}
	view.state.Agents = nil
	window.processNotifications(view)
	window.processNotifications(view)
	if len(platform.messages) != 1 || platform.messages[0] != "Water: Agent completed: Codex" {
		t.Fatalf("agent completion notifications=%v", platform.messages)
	}
	manager.markDisconnected(connection)
	window.processNotifications(view)
	window.processNotifications(view)
	if len(platform.messages) != 2 {
		t.Fatalf("connection notifications=%v", platform.messages)
	}
	view.config.UI.SystemNotifications = false
	manager.mu.Lock()
	manager.connections[connection].entry.Status = "connected"
	manager.mu.Unlock()
	window.processNotifications(view)
	if len(platform.messages) != 2 {
		t.Fatal("disabled notification emitted")
	}
}

func TestBellDoesNotNotify(t *testing.T) {
	for _, agent := range []bool{false, true} {
		t.Run(fmt.Sprint("agent=", agent), func(t *testing.T) {
			manager := NewMultiWorkspaceClient(nil)
			defer manager.Close()
			view := NewWorkspaceClientWithConnection(nil, nil, goconfig.Default(), "")
			terminal, pane := uuid.New(), uuid.New()
			emu := govt.New(80, 24, 10)
			defer func() { delete(view.terminals, terminal); emu.Close() }()
			term := &terminalClient{id: terminal, emu: emu}
			view.terminals[terminal] = term
			if agent {
				view.state.Agents = []any{map[string]any{"kind": "codex", "label": "Codex", "pane_id": pane, "terminal_id": terminal, "status": "running"}}
			}
			if err := manager.AddConnection(ConnectionEntry{ID: uuid.New(), Kind: "local", Status: "connected"}, view, nil, true); err != nil {
				t.Fatal(err)
			}
			platform := &recordingNotifications{}
			window := &EbitengineWindow{multi: manager, platform: platform}
			view.native.Store(window)
			window.processNotifications(view)
			view.applyTerminalEventFor(term, goclient.TerminalPush{Event: goprotocol.TerminalEvent{Seq: 1, Kind: goprotocol.OutputEvent, Data: []byte("\x07\x07")}})
			window.processNotifications(view)
			if emu.BellCount() != 2 || len(platform.messages) != 0 {
				t.Fatalf("bells=%d notifications=%v", emu.BellCount(), platform.messages)
			}
		})
	}
}

func TestShellRunIdentitySuccessiveCompletionsAndDisconnect(t *testing.T) {
	cfg := goconfig.Default()
	cfg.UI.ShellLongRunNotificationSeconds = 1
	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	defer view.Close()
	connection, workspace, tab, pane, terminal := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	window := &EbitengineWindow{}
	start := time.Unix(100, 0)
	messages := []string{}
	targets := []notificationTarget{}
	notify := func(s string, target notificationTarget) bool {
		messages = append(messages, s)
		targets = append(targets, target)
		return true
	}
	set := func(name string, pid int, started string) {
		tree, err := json.Marshal(map[string]any{"type": "leaf", "pane_id": pane, "terminal": map[string]any{"summary": map[string]any{"terminal_id": terminal, "process": "running", "process_name": name, "process_pid": pid, "process_started": started}}})
		if err != nil {
			t.Fatal(err)
		}
		view.state.Workspaces = []gomodel.WorkspaceDump{{ID: workspace, Tabs: []gomodel.TabDump{{ID: tab, Tree: tree}}}}
	}
	tick := func(seconds int, status string, missing bool) {
		hosts := []nativeHost{{entry: ConnectionEntry{ID: connection, Status: status}, view: view, state: view.state}}
		if missing {
			hosts = nil
		}
		now := start.Add(time.Duration(seconds) * time.Second)
		window.updateLongRunIndicators(hosts, now)
		window.notificationShellRuns = updateShellLongRunNotifications(window, view, hosts, nil, uuid.Nil, false, now, 1, notify)
	}
	set("sleep", 42, "first")
	tick(0, "connected", false)
	tick(2, "connected", false)
	if len(window.longRunTabs) != 1 || len(messages) != 0 {
		t.Fatal("unchanged command handling")
	}
	set("sleep", 43, "second")
	tick(3, "connected", false)
	if len(messages) != 1 || len(window.longRunTabs) != 0 {
		t.Fatalf("same-name PID replacement: messages=%v indicators=%v", messages, window.longRunTabs)
	}
	set("sleep", 43, "third")
	tick(5, "connected", false)
	if len(messages) != 2 {
		t.Fatalf("replacement run suppressed: %v", messages)
	}
	set("bash", 1, "shell")
	tick(7, "connected", false)
	tick(9, "connected", false)
	tick(11, "connected", false)
	if len(messages) != 3 || len(window.notificationShellRuns) != 0 {
		t.Fatalf("completion repeated or retained: %v", messages)
	}
	for _, missing := range []bool{false, true} {
		set("sleep", 44, "disconnect")
		tick(12, "connected", false)
		tick(15, "disconnected", missing)
		if len(messages) != 3 || len(window.notificationShellRuns) != 0 {
			t.Fatalf("disconnect completed command: %v", messages)
		}
	}
	for i, message := range messages {
		if message != "Long-running command: sleep" {
			t.Fatalf("identity leaked into label: %q", message)
		}
		if targets[i] != (notificationTarget{Connection: connection, Workspace: workspace, Tab: tab, Pane: pane}) {
			t.Fatalf("unexpected shell run notification target[%d]: %+v", i, targets[i])
		}
	}
}

func TestShellLongRunRecognitionRetiresWithoutCompletion(t *testing.T) {
	cfg := goconfig.Default()
	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	defer view.Close()
	connection, pane, terminal := uuid.New(), uuid.New(), uuid.New()
	now := time.Unix(100, 0)
	key := connection.String() + ":" + terminal.String()
	window := &EbitengineWindow{notificationShellRuns: map[string]notificationRun{
		key: {name: "node", startedAt: now.Add(-time.Hour), pane: pane},
	}}
	hosts := []nativeHost{{entry: ConnectionEntry{ID: connection, Status: "connected"}, view: view, state: view.state}}
	for _, status := range []string{"Running", "Idle", "Unknown", "Paused", "Completed", "Error"} {
		t.Run(status, func(t *testing.T) {
			agents := map[uuid.UUID]nativeAgent{terminal: {terminal: terminal, pane: pane, kind: "pi", status: status}}
			next := updateShellLongRunNotifications(window, view, hosts, agents, uuid.Nil, false, now, 1, func(message string, _ notificationTarget) bool {
				t.Errorf("recognized agent emitted shell notification: %s", message)
				return true
			})
			if len(next) != 0 {
				t.Fatal("recognized agent retained shell timer")
			}
		})
	}
}

func TestNotificationClickWakesWindowAndFocusesTargetPane(t *testing.T) {
	cfg := goconfig.Default()
	cfg.UI.SystemNotifications = true
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	// Create a real server + session for the target connection so pane.focus
	// and tab.activate go through the actual server dispatcher and push.selection.
	targetView, _, _ := webPanelFixture(t, "")
	targetView.invalidate = func() {}
	runDone := make(chan struct{})
	go func() {
		targetView.Run()
		close(runDone)
	}()
	t.Cleanup(func() {
		_ = targetView.session.Close()
		targetView.Close()
		<-runDone
	})

	dispatch := func(command map[string]any) map[string]any {
		t.Helper()
		var res map[string]any
		if err := targetView.session.Dispatch(command, &res); err != nil {
			t.Fatalf("dispatch %v: %v", command["type"], err)
		}
		return res
	}
	ws1 := nativeUUID(dispatch(map[string]any{"type": "workspace.new"})["workspace_id"])
	tab1 := nativeUUID(dispatch(map[string]any{"type": "tab.new", "workspace_id": ws1})["tab_id"])
	splitRes := dispatch(map[string]any{"type": "pane.split", "direction": "right"})
	targetPane := nativeUUID(splitRes["pane_id"])

	ws2 := nativeUUID(dispatch(map[string]any{"type": "workspace.new"})["workspace_id"])
	dispatch(map[string]any{"type": "workspace.activate", "workspace_id": ws2})

	waitState := func(desc string, pred func(gomodel.StateDump) bool) gomodel.StateDump {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			targetView.mu.RLock()
			state := targetView.state
			targetView.mu.RUnlock()
			if pred(state) {
				return state
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for %s", desc)
		return gomodel.StateDump{}
	}

	waitState("ws2 active with ws1/tab1/targetPane present", func(s gomodel.StateDump) bool {
		return s.ActiveWorkspace != nil && *s.ActiveWorkspace == ws2 && stateHasPane(s, targetPane) && stateHasTab(s, tab1)
	})

	otherView := NewWorkspaceClientWithConnection(nil, nil, cfg, "other")
	defer otherView.Close()
	otherID := uuid.New()
	targetID := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: otherID, Kind: "remote", Status: "connected"}, otherView, nil, true); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddConnection(ConnectionEntry{ID: targetID, Kind: "local", Status: "connected"}, targetView, nil, false); err != nil {
		t.Fatal(err)
	}

	platform := &recordingNotifications{}
	window := &EbitengineWindow{
		multi:    manager,
		platform: platform,
		views:    map[*WorkspaceClient]*nativeView{targetView: {remoteFocused: true}},
	}

	// 1. Click notification pointing to targetPane in ws1/tab1 on non-active connection.
	payload, err := json.Marshal(notificationTarget{
		Connection: targetID,
		Workspace:  ws1,
		Tab:        tab1,
		Pane:       targetPane,
	})
	if err != nil {
		t.Fatal(err)
	}
	window.menuAction("notification-click:" + string(payload))
	if len(platform.shows) != 1 {
		t.Fatalf("expected window show on notification click, got %v", platform.shows)
	}
	if manager.ActiveConnectionID() != targetID {
		t.Fatalf("active connection=%v want %v", manager.ActiveConnectionID(), targetID)
	}
	if window.view(targetView).remoteFocused {
		t.Fatal("remote input remained focused after notification click")
	}
	waitState("targetPane focused in ws1", func(s gomodel.StateDump) bool {
		return s.ActiveWorkspace != nil && *s.ActiveWorkspace == ws1 &&
			s.FocusedPane != nil && *s.FocusedPane == targetPane
	})

	// 2. If the target pane was closed before the click, fall back to its tab.
	dispatch(map[string]any{"type": "pane.close", "pane_id": targetPane})
	dispatch(map[string]any{"type": "workspace.activate", "workspace_id": ws2})
	waitState("ws2 active and targetPane gone", func(s gomodel.StateDump) bool {
		return s.ActiveWorkspace != nil && *s.ActiveWorkspace == ws2 && !stateHasPane(s, targetPane)
	})
	window.menuAction("notification-click:" + string(payload))
	waitState("fallback to tab1 in ws1", func(s gomodel.StateDump) bool {
		return s.ActiveWorkspace != nil && *s.ActiveWorkspace == ws1 &&
			s.Workspace != nil && s.Workspace.ActiveTab != nil && *s.Workspace.ActiveTab == tab1
	})

	// 3. If the target tab was also closed, fall back to its workspace.
	dispatch(map[string]any{"type": "tab.close", "tab_id": tab1})
	dispatch(map[string]any{"type": "workspace.activate", "workspace_id": ws2})
	waitState("ws2 active and tab1 gone", func(s gomodel.StateDump) bool {
		return s.ActiveWorkspace != nil && *s.ActiveWorkspace == ws2 && !stateHasTab(s, tab1)
	})
	window.menuAction("notification-click:" + string(payload))
	waitState("fallback to ws1", func(s gomodel.StateDump) bool {
		return s.ActiveWorkspace != nil && *s.ActiveWorkspace == ws1
	})

	// 4. Empty or invalid payload still wakes the window without error.
	window.menuAction("notification-click:")
	window.menuAction("notification-click:{bad-json")
	if len(platform.shows) != 5 {
		t.Fatalf("expected 5 show calls total, got %d", len(platform.shows))
	}
}

func TestSidebarAgentClearsStaleOSCTitleAcrossForegroundTransitions(t *testing.T) {
	c := NewWorkspaceClientWithConnection(nil, nil, goconfig.Default(), "")
	model := gomodel.New()
	ws := model.CreateWorkspace("Computer Use")
	_, pane, err := model.CreateTab(ws, "shell", true)
	if err != nil {
		t.Fatal(err)
	}
	terminal := uuid.New()
	if err := model.InstallTerminal(pane, gomodel.TerminalMeta{TerminalID: terminal, ProcessName: "zsh", ProcessPID: 100, ProcessStarted: "100"}); err != nil {
		t.Fatal(err)
	}
	emu := govt.New(80, 24, 10)
	defer emu.Close()
	c.terminals[terminal] = &terminalClient{id: terminal, emu: emu}

	agyProfile := goagent.Profile{
		ID:           "7d9854b7-5dc1-4423-971f-6d1c6031c103",
		Name:         "Agy",
		Enabled:      true,
		StatusSource: "osc",
		OSCApp:       "antigravity",
		Rules: []goagent.Rule{{All: []goagent.Condition{{Field: "executable", Op: "exact", Value: "agy"}}}},
	}
	agyDetected := func(pid int) *goagent.DetectedAgent {
		p := agyProfile
		run := goagent.Process{Name: "agy", PID: pid, PGID: pid, Started: fmt.Sprintf("%d", pid), Args: []string{"agy"}}
		return &goagent.DetectedAgent{Kind: p.ID, Profile: &p, Run: &run}
	}

	// 1. ssh sets an OSC title, exits back to zsh, then agy starts without emitting OSC 0/2.
	model.SetTerminalForegroundIdentity(terminal, goagent.Process{Name: "ssh", PID: 200, Started: "200"}, nil)
	c.applyState(model.Dump())
	emu.Write([]byte("\x1b]0;root@OpenWrt-Lab2: ~\x07"))
	if got := emu.Title(); got != "root@OpenWrt-Lab2: ~" {
		t.Fatalf("expected ssh title before exit, got %q", got)
	}
	model.SetTerminalForegroundIdentity(terminal, goagent.Process{Name: "zsh", PID: 100, Started: "100"}, nil)
	c.applyState(model.Dump())
	if got := emu.Title(); got != "" {
		t.Fatalf("expected stale ssh title cleared on return to zsh, got %q", got)
	}
	model.SetTerminalForegroundIdentity(terminal, goagent.Process{Name: "agy", PID: 300, Started: "300"}, agyDetected(300))
	c.applyState(model.Dump())
	agents := c.sidebarAgents(c.state)
	if len(agents) != 1 || agents[0].label != "Agy" || agents[0].titleSource != "kind" {
		t.Fatalf("expected Agy fallback title after ssh->zsh->agy, got %#v", agents)
	}

	// 2. Return to zsh with a replayed stale OSC title, then launch agy -> cleared.
	model.SetTerminalForegroundIdentity(terminal, goagent.Process{Name: "zsh", PID: 100, Started: "100"}, nil)
	c.applyState(model.Dump())
	emu.WriteReplay([]byte("\x1b]0;root@OpenWrt-Lab2: ~\x07"))
	model.SetTerminalForegroundIdentity(terminal, goagent.Process{Name: "agy", PID: 301, Started: "301"}, agyDetected(301))
	c.applyState(model.Dump())
	agents = c.sidebarAgents(c.state)
	if len(agents) != 1 || agents[0].label != "Agy" || agents[0].titleSource != "kind" {
		t.Fatalf("expected replayed stale title cleared on zsh->agy, got %#v", agents)
	}

	// 3. Return to zsh, launch codex which immediately emits a live OSC title before poll -> preserved.
	model.SetTerminalForegroundIdentity(terminal, goagent.Process{Name: "zsh", PID: 100, Started: "100"}, nil)
	c.applyState(model.Dump())
	emu.Write([]byte("\x1b]0;Codex live task\x07"))
	model.SetTerminalForegroundIdentity(terminal, goagent.Process{Name: "codex", PID: 400, Started: "400"}, goagent.Detect("codex", []string{"codex"}))
	c.applyState(model.Dump())
	agents = c.sidebarAgents(c.state)
	if len(agents) != 1 || agents[0].label != "Codex live task" || agents[0].titleSource != "osc" {
		t.Fatalf("expected fresh agent OSC title preserved, got %#v", agents)
	}

	// 4. Exited agent keeps its own OSC title.
	exitCode := int32(0)
	model.SetTerminalExit(terminal, &exitCode)
	c.applyState(model.Dump())
	agents = c.sidebarAgents(c.state)
	if len(agents) != 1 || agents[0].label != "Codex live task" || agents[0].titleSource != "osc" || agents[0].status != "Completed" {
		t.Fatalf("expected exited agent to keep its OSC title, got %#v", agents)
	}
}
