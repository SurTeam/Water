package goui

import (
	"bytes"
	"encoding/json"
	"github.com/hajimehoshi/ebiten/v2"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/google/uuid"
)

type foregroundIdentity struct {
	name    string
	pid     int
	started string
}

type notificationTarget struct {
	Connection uuid.UUID `json:"connection_id,omitempty"`
	Workspace  uuid.UUID `json:"workspace_id,omitempty"`
	Tab        uuid.UUID `json:"tab_id,omitempty"`
	Pane       uuid.UUID `json:"pane_id,omitempty"`
}

type notificationRun struct {
	identity  foregroundIdentity
	name      string
	startedAt time.Time
	notified  bool
	workspace uuid.UUID
	tab       uuid.UUID
	pane      uuid.UUID
}

type foregroundCommand struct {
	pane, terminal uuid.UUID
	workspace, tab uuid.UUID
	name           string
	identity       foregroundIdentity
}

// Baseline the first snapshot, then report meaningful Agent transitions and
// long-running work. Shell long-run notifications only fire when the shell's
// foreground state actually changes after a command has been running long
// enough (e.g. the prompt returns after a long command finishes), not merely
// because a command has been running a while.
// maybeFitWindowHeight shrinks the window when the screen it is on can no
// longer hold its height, for example after a drag from an external display
// onto the built-in display. Width and horizontal position stay as they are.
func (w *EbitengineWindow) maybeFitWindowHeight() {
	if w.isFullscreen() || w.isMinimized() {
		return
	}
	x, y := ebiten.WindowPosition()
	width, height := ebiten.WindowSize()
	monitor := ebiten.Monitor()
	if w.fitWindowSeen && w.fitWindowX == x && w.fitWindowY == y && w.fitWindowW == width && w.fitWindowH == height && w.fitMonitor == monitor {
		return
	}
	w.fitWindowSeen = true
	w.fitWindowX, w.fitWindowY, w.fitWindowW, w.fitWindowH, w.fitMonitor = x, y, width, height, monitor
	fitWindowHeightToScreen()
}

// notificationStateFingerprint hashes connection count, connection status and
// state revisions without allocations so idle and pointer-only frames skip
// scanning agents and shell foreground commands until state changes or 1s passes.
func (w *EbitengineWindow) notificationStateFingerprint() uint64 {
	const offset64 = 14695981039346656037
	const prime64 = 1099511628211
	h := uint64(offset64)
	mix := func(v uint64) {
		h ^= v
		h *= prime64
	}
	w.multi.mu.RLock()
	mix(uint64(len(w.multi.order)))
	for _, id := range w.multi.order {
		conn := w.multi.connections[id]
		if conn == nil {
			continue
		}
		for i := 0; i < len(id); i++ {
			mix(uint64(id[i]))
		}
		for i := 0; i < len(conn.entry.Status); i++ {
			mix(uint64(conn.entry.Status[i]))
		}
		if conn.view != nil {
			conn.view.mu.RLock()
			rev := conn.view.state.StateRevision
			conn.view.mu.RUnlock()
			mix(rev)
		}
	}
	w.multi.mu.RUnlock()
	return h
}

func (w *EbitengineWindow) syncLiveViews(active *WorkspaceClient, focused bool) {
	w.multi.mu.RLock()
	if len(w.views) == 1 && len(w.multi.connections) == 1 {
		var only *WorkspaceClient
		for _, conn := range w.multi.connections {
			only = conn.view
		}
		w.multi.mu.RUnlock()
		for view := range w.views {
			if view != only {
				delete(w.views, view)
				continue
			}
			view.updateWindowFocus(focused && view == active)
		}
		return
	}
	var live []*WorkspaceClient
	for _, conn := range w.multi.connections {
		live = append(live, conn.view)
	}
	w.multi.mu.RUnlock()
	for view := range w.views {
		found := false
		for _, candidate := range live {
			if candidate == view {
				found = true
				break
			}
		}
		if !found {
			delete(w.views, view)
			continue
		}
		view.updateWindowFocus(focused && view == active)
	}
}

func (w *EbitengineWindow) processNotifications(c *WorkspaceClient) {
	w.processNotificationsAt(c, false, time.Now())
}

func (w *EbitengineWindow) processNotificationsAt(c *WorkspaceClient, windowFocused bool, now time.Time) {
	hosts := w.hosts()
	hostAgents := make([][]nativeAgent, len(hosts))
	hostCommands := make([][]foregroundCommand, len(hosts))
	agents := map[string]nativeAgent{}
	agentsByTerminal := map[uuid.UUID]nativeAgent{}
	connections := map[uuid.UUID]string{}
	for i, host := range hosts {
		connections[host.entry.ID] = host.entry.Status
		list := host.view.sidebarAgents(host.state)
		hostAgents[i] = list
		hostCommands[i] = host.view.cachedForegroundCommands(host.state)
		for _, a := range list {
			key := host.entry.ID.String() + ":" + a.pane.String()
			agents[key] = a
			agentsByTerminal[a.terminal] = a
		}
	}
	w.updateLongRunIndicatorsWithData(hosts, hostAgents, hostCommands, now)
	config := c.currentConfig().UI
	notify := func(body string, target notificationTarget) bool {
		if !config.SystemNotifications {
			return false
		}
		if platform, ok := w.platform.(interface {
			Notify(string, string, notificationTarget)
		}); ok {
			platform.Notify("Water", body, target)
			return true
		}
		if platform, ok := w.platform.(interface{ Notify(string, string) }); ok {
			platform.Notify("Water", body)
			return true
		}
		return false
	}
	baseline := w.notificationAgents != nil
	if baseline && config.SystemNotifications {
		for key, current := range agents {
			if _, exists := w.notificationAgents[key]; exists || !current.running {
				continue
			}
			connection, _, _ := strings.Cut(key, ":")
			connectionID := nativeUUID(connection)
			if connections[connectionID] == "connected" && w.notificationConnections[connectionID] == "connected" {
				notify(c.trf("Agent started: %s", current.label), agentNotificationTarget(connectionID, current))
			}
		}
		for key, old := range w.notificationAgents {
			connection, _, _ := strings.Cut(key, ":")
			connectionID := nativeUUID(connection)
			if status, exists := connections[connectionID]; !exists || status != "connected" || w.notificationConnections[connectionID] != "connected" {
				continue
			}
			current, exists := agents[key]
			if !old.running {
				continue
			}
			if !exists {
				if old.status != "Error" && old.status != "Completed" && old.status != "Idle" {
					notify(c.trf("Agent completed: %s", old.label), agentNotificationTarget(connectionID, old))
				}
				continue
			}
			if current.status == old.status {
				continue
			}
			target := agentNotificationTarget(connectionID, current)
			switch current.status {
			case "Idle", "Completed":
				if old.status != "Error" && old.status != "Completed" {
					notify(c.trf("Agent completed: %s", current.label), target)
				}
			case "Paused":
				notify(c.trf("Agent paused; it may need your attention: %s", current.label), target)
			case "Error":
				notify(c.trf("Agent reported an error: %s", current.label), target)
			}
		}
		for id, status := range connections {
			old, exists := w.notificationConnections[id]
			if exists && old == "connected" && status != "connected" {
				notify(c.tr("Remote connection lost. Reconnecting."), notificationTarget{Connection: id})
			}
			if exists && old != "connected" && status == "connected" {
				notify(c.tr("Remote connection restored."), notificationTarget{Connection: id})
			}
		}
	}

	activeConnection := w.multi.ActiveConnectionID()
	w.notificationShellRuns = updateShellLongRunNotificationsWithData(
		w, c, hosts, hostCommands, agentsByTerminal, activeConnection, windowFocused, now, config.ShellLongRunNotificationSeconds, notify,
	)
	w.notificationAgents = agents
	w.notificationConnections = connections
}

func updateShellLongRunNotifications(w *EbitengineWindow, c *WorkspaceClient, hosts []nativeHost, agents map[uuid.UUID]nativeAgent, activeConnection uuid.UUID, windowFocused bool, now time.Time, thresholdSeconds int, notify func(string, notificationTarget) bool) map[string]notificationRun {
	return updateShellLongRunNotificationsWithData(w, c, hosts, nil, agents, activeConnection, windowFocused, now, thresholdSeconds, notify)
}

func updateShellLongRunNotificationsWithData(w *EbitengineWindow, c *WorkspaceClient, hosts []nativeHost, hostCommands [][]foregroundCommand, agents map[uuid.UUID]nativeAgent, activeConnection uuid.UUID, windowFocused bool, now time.Time, thresholdSeconds int, notify func(string, notificationTarget) bool) map[string]notificationRun {
	next := make(map[string]notificationRun)
	currentKeys := make(map[string]bool)
	for i, host := range hosts {
		if host.entry.Status != "" && host.entry.Status != "connected" && host.entry.Status != "online" {
			continue
		}
		var commands []foregroundCommand
		if i < len(hostCommands) {
			commands = hostCommands[i]
		} else {
			commands = host.view.cachedForegroundCommands(host.state)
		}
		for _, command := range commands {
			if _, isAgent := agents[command.terminal]; isAgent || isInteractiveShell(command.name) {
				continue
			}
			key := host.entry.ID.String() + ":" + command.terminal.String()
			currentKeys[key] = true
			run := w.notificationShellRuns[key]
			var previous *notificationRun
			if !run.startedAt.IsZero() && run.identity != command.identity {
				// Preserve the completed run before replacing the current record.
				completed := run
				previous = &completed
				run = notificationRun{name: command.name, identity: command.identity, startedAt: now, workspace: command.workspace, tab: command.tab, pane: command.pane}
			} else if run.startedAt.IsZero() {
				// First observation of this terminal's foreground command:
				// establish the baseline; no state change yet.
				run = notificationRun{name: command.name, identity: command.identity, startedAt: now, workspace: command.workspace, tab: command.tab, pane: command.pane}
			}
			next[key] = run
			// Notify only when the shell's foreground state actually changed
			// (previous != nil) and the previous command had been running
			// past the threshold before the change. A command that has simply
			// been running for a while, with no state change, does not notify.
			if previous == nil {
				continue
			}
			threshold := time.Duration(thresholdSeconds) * time.Second
			if thresholdSeconds <= 0 || previous.notified || now.Sub(previous.startedAt) < threshold ||
				windowFocused || paneIsFocused(hosts, host.entry.ID, command.pane, activeConnection) {
				continue
			}
			notify(c.trf("Long-running command: %s", previous.name), notificationTarget{
				Connection: host.entry.ID,
				Workspace:  previous.workspace,
				Tab:        previous.tab,
				Pane:       previous.pane,
			})
		}
	}
	// Detect commands that disappeared (exited back to the shell prompt or a
	// new interactive shell took over). A long-running command finishing is
	// itself a shell state change and should notify.
	for key, run := range w.notificationShellRuns {
		_, terminal, _ := strings.Cut(key, ":")
		if _, recognized := agents[nativeUUID(terminal)]; recognized {
			// Recognition retires shell tracking; it is not command completion.
			continue
		}
		if currentKeys[key] {
			continue
		}
		if run.notified || thresholdSeconds <= 0 || now.Sub(run.startedAt) < time.Duration(thresholdSeconds)*time.Second {
			continue
		}
		connection, _, _ := strings.Cut(key, ":")
		connectionID := nativeUUID(connection)
		if !agentConnectionConnected(hosts, connectionID) || windowFocused || paneIsFocused(hosts, connectionID, run.pane, activeConnection) {
			continue
		}
		notify(c.trf("Long-running command: %s", run.name), notificationTarget{
			Connection: connectionID,
			Workspace:  run.workspace,
			Tab:        run.tab,
			Pane:       run.pane,
		})
	}
	return next
}

func agentNotificationTarget(connection uuid.UUID, agent nativeAgent) notificationTarget {
	return notificationTarget{
		Connection: connection,
		Workspace:  agent.workspace,
		Tab:        agent.tab,
		Pane:       agent.pane,
	}
}

func (w *EbitengineWindow) activateNotificationTarget(target notificationTarget) {
	w.menuAction("show-window")
	if target.Connection == uuid.Nil || w.multi == nil {
		return
	}
	view := w.connectionView(target.Connection)
	if view == nil {
		return
	}
	w.multi.ActivateConnection(target.Connection)
	if w.views != nil {
		w.view(view).remoteFocused = false
	}
	if view.session == nil {
		return
	}
	view.mu.RLock()
	state := view.state
	view.mu.RUnlock()
	switch {
	case target.Pane != uuid.Nil && stateHasPane(state, target.Pane):
		_ = view.session.DispatchAsync(map[string]any{"type": "pane.focus", "pane_id": target.Pane})
	case target.Tab != uuid.Nil && stateHasTab(state, target.Tab):
		_ = view.session.DispatchAsync(map[string]any{"type": "tab.activate", "tab_id": target.Tab})
	case target.Workspace != uuid.Nil && stateHasWorkspace(state, target.Workspace):
		_ = view.session.DispatchAsync(map[string]any{"type": "workspace.activate", "workspace_id": target.Workspace})
	}
}

func stateHasPane(state gomodel.StateDump, pane uuid.UUID) bool {
	if pane == uuid.Nil {
		return false
	}
	for _, workspace := range state.Workspaces {
		for _, tab := range workspace.Tabs {
			var root paneTree
			if json.Unmarshal(tab.Tree, &root) == nil && treeHasPane(&root, pane) {
				return true
			}
		}
	}
	return false
}

func stateHasTab(state gomodel.StateDump, tabID uuid.UUID) bool {
	if tabID == uuid.Nil {
		return false
	}
	for _, workspace := range state.Workspaces {
		for _, tab := range workspace.Tabs {
			if tab.ID == tabID {
				return true
			}
		}
	}
	return false
}

func stateHasWorkspace(state gomodel.StateDump, workspaceID uuid.UUID) bool {
	if workspaceID == uuid.Nil {
		return false
	}
	for _, workspace := range state.Workspaces {
		if workspace.ID == workspaceID {
			return true
		}
	}
	return false
}

func agentConnectionConnected(hosts []nativeHost, connection uuid.UUID) bool {
	for _, host := range hosts {
		if host.entry.ID == connection {
			return host.entry.Status == "" || host.entry.Status == "connected" || host.entry.Status == "online"
		}
	}
	return false
}

func paneIsFocused(hosts []nativeHost, connection, pane, activeConnection uuid.UUID) bool {
	if connection != activeConnection {
		return false
	}
	for _, host := range hosts {
		if host.entry.ID == connection {
			return host.state.FocusedPane != nil && *host.state.FocusedPane == pane
		}
	}
	return false
}

func foregroundCommands(state gomodel.StateDump) []foregroundCommand {
	commands := map[uuid.UUID]foregroundCommand{}
	for _, workspace := range state.Workspaces {
		for _, tab := range workspace.Tabs {
			var root paneTree
			if json.Unmarshal(tab.Tree, &root) == nil {
				tabCommands := map[uuid.UUID]foregroundCommand{}
				collectForegroundCommands(&root, tabCommands)
				for id, command := range tabCommands {
					command.workspace, command.tab = workspace.ID, tab.ID
					commands[id] = command
				}
			}
		}
	}
	out := make([]foregroundCommand, 0, len(commands))
	for _, command := range commands {
		out = append(out, command)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].terminal.String() < out[j].terminal.String() })
	return out
}

func collectForegroundCommands(node *paneTree, commands map[uuid.UUID]foregroundCommand) {
	if node == nil {
		return
	}
	if node.Type == "leaf" {
		if node.Terminal == nil || node.Terminal.Summary.TerminalID == uuid.Nil || !terminalProcessRunning(node.Terminal.Summary.Process) {
			return
		}
		name := strings.TrimSpace(node.Terminal.Summary.ProcessName)
		if name != "" {
			commands[node.Terminal.Summary.TerminalID] = foregroundCommand{pane: node.PaneID, terminal: node.Terminal.Summary.TerminalID, name: name, identity: foregroundIdentity{name, node.Terminal.Summary.ProcessPID, node.Terminal.Summary.ProcessStarted}}
		}
		return
	}
	collectForegroundCommands(node.First, commands)
	collectForegroundCommands(node.Second, commands)
}

func terminalProcessRunning(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte(`"running"`))
}

func isInteractiveShell(name string) bool {
	base := strings.TrimPrefix(strings.ToLower(filepath.Base(name)), "-")
	switch base {
	case "sh", "bash", "zsh", "fish", "ksh", "dash", "nu", "pwsh", "powershell", "cmd":
		return true
	default:
		return false
	}
}

func agentNotificationStatus(raw any) (string, bool) {
	if raw == "running" {
		return "Running", true
	}
	status, ok := raw.(map[string]any)
	if !ok {
		return "Exited", false
	}
	exited, ok := status["exited"].(map[string]any)
	if !ok {
		return "Exited", false
	}
	code, ok := exited["code"]
	if !ok || code == nil {
		return "Completed", false
	}
	switch value := code.(type) {
	case float64:
		if value == 0 {
			return "Completed", false
		}
	case int:
		if value == 0 {
			return "Completed", false
		}
	case int32:
		if value == 0 {
			return "Completed", false
		}
	case int64:
		if value == 0 {
			return "Completed", false
		}
	case *int32:
		if value == nil || *value == 0 {
			return "Completed", false
		}
	}
	return "Error", false
}
