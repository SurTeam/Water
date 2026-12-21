package goui

import (
	"net/url"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

func (c *WorkspaceClient) SetWorkspaceDefaultCWD(wsID uuid.UUID, dir string) {
	if c == nil || wsID == uuid.Nil {
		return
	}
	dir = strings.TrimSpace(dir)
	if dir != "" {
		dir = cleanBrowserPath(dir)
	}
	c.mu.Lock()
	if c.workspaceDefaultCWD == nil {
		c.workspaceDefaultCWD = make(map[uuid.UUID]string)
	}
	c.workspaceDefaultCWD[wsID] = dir
	for i := range c.state.Workspaces {
		if c.state.Workspaces[i].ID == wsID {
			c.state.Workspaces[i].DefaultCWD = dir
			break
		}
	}
	sess := c.session
	c.mu.Unlock()
	if sess != nil {
		_ = sess.DispatchAsync(map[string]any{
			"type":         "workspace.set_default_cwd",
			"workspace_id": wsID,
			"cwd":          dir,
		})
	}
}

func (c *WorkspaceClient) WorkspaceDefaultCWD(wsID uuid.UUID) string {
	if c == nil || wsID == uuid.Nil {
		return ""
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.workspaceDefaultCWD != nil {
		if dir, ok := c.workspaceDefaultCWD[wsID]; ok {
			return dir
		}
	}
	for _, ws := range c.state.Workspaces {
		if ws.ID == wsID {
			return ws.DefaultCWD
		}
	}
	return ""
}

// Carry the active pane's standard OSC 7 directory through AppCommand. The
// server prefers live process CWD, with OSC 7 as the portable fallback; an old
// OSC report must not undo a later cd in a shell without directory integration.
// When a workspace has an explicit default folder set, new tabs inherit that
// workspace folder while pane splits keep using the focused pane's CWD.
func (c *WorkspaceClient) creationCommand(kind string) map[string]any {
	command := map[string]any{"type": kind}
	var activeWS uuid.UUID
	c.mu.RLock()
	if c.state.ActiveWorkspace != nil {
		activeWS = *c.state.ActiveWorkspace
		if kind == "tab.new" {
			command["workspace_id"] = activeWS
		}
	}
	if c.state.FocusedPane != nil && (strings.HasPrefix(kind, "pane.") || kind == "tab.new") {
		command["pane_id"] = *c.state.FocusedPane
	}
	c.mu.RUnlock()
	if kind != "tab.new" && kind != "pane.split" {
		return command
	}
	if kind == "tab.new" && activeWS != uuid.Nil {
		if defDir := c.WorkspaceDefaultCWD(activeWS); defDir != "" {
			command["cwd"] = defDir
			return command
		}
	}
	id, ok := c.activeTerminalID()
	if !ok {
		return command
	}
	c.mu.RLock()
	term := c.terminals[id]
	c.mu.RUnlock()
	if term == nil {
		return command
	}
	term.mu.RLock()
	uri := term.snapshot.WorkingDirectoryURI
	term.mu.RUnlock()
	if u, err := url.Parse(uri); err == nil && u.Scheme == "file" && filepath.IsAbs(u.Path) {
		command["cwd"] = u.Path
	}
	return command
}
