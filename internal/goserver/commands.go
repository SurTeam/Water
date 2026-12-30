package goserver

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/SurTeam/Water/internal/goagent"
	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/SurTeam/Water/internal/goterminal"
	"github.com/google/uuid"
)

func (s *Server) command(ss *session, msg goprotocol.WireMessage) error {
	var p struct {
		Command json.RawMessage `json:"command"`
	}
	if err := json.Unmarshal(msg.Params, &p); err != nil {
		return err
	}
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(p.Command, &head); err != nil {
		return err
	}
	if strings.HasPrefix(head.Type, "internal.") {
		return errors.New("internal commands cannot be dispatched by a client")
	}

	id := uuid.New()
	ignoreResize := false
	// Reject delayed resize frames from a background GUI. CLI resize commands
	// remain available for scenarios and explicit terminal control.
	if head.Type == "terminal.resize" {
		s.sessionsMu.RLock()
		_, gui := s.sessions[ss]
		allowed := !gui || s.focusedSession == nil || s.focusedSession == ss
		s.sessionsMu.RUnlock()
		if !allowed {
			ignoreResize = true
		}
	}
	op := OperationSnapshot{
		ID:      id,
		Command: append(json.RawMessage(nil), p.Command...),
		Status:  "running",
	}
	var result any
	var rpcErr *goprotocol.RPCError
	if ignoreResize {
		result = map[string]any{"ignored": true}
	} else {
		result, rpcErr = s.executeCommand(head.Type, p.Command)
	}
	if rpcErr != nil {
		op.Status = "failed"
		op.Error = rpcErr
	} else {
		op.Status = "succeeded"
		op.Result = result
		if !ignoreResize {
			s.recordCommandEvents(head.Type, p.Command, result)
			s.pushSelection(ss, head.Type, result)
			// PTY input does not change the workspace model. Its echo arrives
			// on the terminal stream; avoid rebuilding every client's layout
			// for each keystroke or paste chunk.
			if head.Type != "terminal.send_text" && head.Type != "terminal.send_bytes" {
				s.broadcastSnapshot()
			}
		}
	}
	s.opsMu.Lock()
	s.ops[id] = op
	s.opOrder = append(s.opOrder, id)
	const maxOperationHistory = 4096
	if len(s.opOrder) > maxOperationHistory {
		drop := s.opOrder[0]
		s.opOrder = s.opOrder[1:]
		delete(s.ops, drop)
	}
	s.opsMu.Unlock()

	return ss.write(goprotocol.Success(msg.RequestID, map[string]uuid.UUID{
		"operation_id": id,
	}))
}

func (s *Server) executeCommand(kind string, raw json.RawMessage) (any, *goprotocol.RPCError) {
	switch kind {
	case "agents.probe_providers":
		return probeAgentProvidersCommand(raw), nil
	case "terminal.send_text", "terminal.send_bytes", "terminal.resize":
		// PTY writes and resizes are bounded per pane, but a stalled program must
		// never hold the global command lock. Only terminal resolution and the
		// recovery admission check use that lock.
		return s.executeTerminalIOCommand(kind, raw)
	}
	s.commandMu.Lock()
	if s.recoveryActiveLocked() {
		s.commandMu.Unlock()
		return nil, &goprotocol.RPCError{Code: "RECOVERY_IN_PROGRESS", Message: "server restart is being prepared; retry after completion"}
	}
	if kind == "agents.test" {
		sample, err := s.prepareAgentTest(raw)
		s.commandMu.Unlock()
		if err != nil {
			return nil, &goprotocol.RPCError{Code: "AGENT_COMMAND_FAILED", Message: err.Error()}
		}
		result, err := sample()
		if err != nil {
			return nil, &goprotocol.RPCError{Code: "AGENT_COMMAND_FAILED", Message: err.Error()}
		}
		return result, nil
	}
	defer s.commandMu.Unlock()
	return s.executeCommandUnlocked(kind, raw)
}

func probeAgentCommand(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, "/\\") {
		return false
	}
	if _, err := exec.LookPath(name); err == nil {
		return true
	}
	home, _ := os.UserHomeDir()
	candidates := []string{
		"/opt/homebrew/bin/" + name,
		"/usr/local/bin/" + name,
	}
	if home != "" {
		candidates = append([]string{
			filepath.Join(home, ".local", "bin", name),
			filepath.Join(home, ".bun", "bin", name),
			filepath.Join(home, "bin", name),
		}, candidates...)
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func probeAgentProvidersCommand(raw json.RawMessage) map[string]any {
	var c struct {
		Providers []string `json:"providers"`
	}
	_ = json.Unmarshal(raw, &c)
	providers := c.Providers
	if len(providers) == 0 {
		providers = []string{"claude", "pi", "codex"}
	}
	available := make(map[string]bool, len(providers))
	for _, p := range providers {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		available[p] = probeAgentCommand(p)
	}
	return map[string]any{"type": "agent_providers", "available": available}
}

func (s *Server) executeTerminalIOCommand(kind string, raw json.RawMessage) (any, *goprotocol.RPCError) {
	fail := func(code string, err error) (any, *goprotocol.RPCError) {
		return nil, &goprotocol.RPCError{Code: code, Message: err.Error()}
	}
	var terminalID, paneID *uuid.UUID
	var text string
	var values []int
	var size goprotocol.TerminalSize
	var cellWidth, cellHeight int

	switch kind {
	case "terminal.send_text":
		var c struct {
			TerminalID *uuid.UUID `json:"terminal_id"`
			PaneID     *uuid.UUID `json:"pane_id"`
			Text       string     `json:"text"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		terminalID, paneID, text = c.TerminalID, c.PaneID, c.Text
	case "terminal.send_bytes":
		var c struct {
			TerminalID *uuid.UUID `json:"terminal_id"`
			PaneID     *uuid.UUID `json:"pane_id"`
			Bytes      []int      `json:"bytes"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		terminalID, paneID, values = c.TerminalID, c.PaneID, c.Bytes
	case "terminal.resize":
		var c struct {
			TerminalID *uuid.UUID `json:"terminal_id"`
			PaneID     *uuid.UUID `json:"pane_id"`
			Columns    int        `json:"columns"`
			Lines      int        `json:"lines"`
			CellWidth  int        `json:"cell_width"`
			CellHeight int        `json:"cell_height"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		terminalID, paneID = c.TerminalID, c.PaneID
		size = goprotocol.TerminalSize{Columns: c.Columns, Lines: c.Lines}.Normalized()
		cellWidth, cellHeight = c.CellWidth, c.CellHeight
		if cellWidth < 0 || cellWidth > 1024 || cellHeight < 0 || cellHeight > 1024 {
			return fail("INVALID_COMMAND", errors.New("cell dimensions must be between 0 and 1024"))
		}
	}

	s.commandMu.Lock()
	if s.recoveryActiveLocked() {
		s.commandMu.Unlock()
		return nil, &goprotocol.RPCError{Code: "RECOVERY_IN_PROGRESS", Message: "server restart is being prepared; retry after completion"}
	}
	id, err := s.resolveTerminal(terminalID, paneID)
	s.commandMu.Unlock()
	if err != nil {
		return fail("TERMINAL_NOT_FOUND", err)
	}
	t, ok := s.registry.Get(id)
	if !ok {
		return fail("TERMINAL_NOT_FOUND", errors.New("terminal not found"))
	}

	switch kind {
	case "terminal.send_text":
		if err := t.EnqueueInput([]byte(text)); err != nil {
			return fail("TERMINAL_WRITE_FAILED", err)
		}
		return map[string]any{"type": "terminal_text_sent", "terminal_id": id}, nil
	case "terminal.send_bytes":
		data := make([]byte, len(values))
		for i, v := range values {
			if v < 0 || v > 255 {
				return fail("INVALID_COMMAND", errors.New("byte value out of range"))
			}
			data[i] = byte(v)
		}
		if err := t.EnqueueInput(data); err != nil {
			return fail("TERMINAL_WRITE_FAILED", err)
		}
		return map[string]any{"type": "terminal_bytes_sent", "terminal_id": id}, nil
	case "terminal.resize":
		if err := t.ResizeWithCells(size, cellWidth, cellHeight); err != nil {
			return fail("TERMINAL_RESIZE_FAILED", err)
		}
		s.model.SetTerminalSize(id, size)
		return map[string]any{"type": "terminal_resized", "terminal_id": id, "columns": size.Columns, "lines": size.Lines}, nil
	default:
		panic("unreachable")
	}
}

func (s *Server) executeCommandUnlocked(kind string, raw json.RawMessage) (any, *goprotocol.RPCError) {
	fail := func(code string, err error) (any, *goprotocol.RPCError) {
		return nil, &goprotocol.RPCError{Code: code, Message: err.Error()}
	}

	switch kind {
	case "agents.inspect", "agents.configure":
		result, err := s.agentCommand(kind, raw)
		if err != nil {
			return fail("AGENT_COMMAND_FAILED", err)
		}
		return result, nil
	case "recovery.restore":
		var c struct {
			Layout gomodel.RecoveryLayout `json:"layout"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_RECOVERY", err)
		}
		if err := s.restoreLayout(c.Layout); err != nil {
			return fail("RECOVERY_FAILED", err)
		}
		return map[string]any{"recovery_id": c.Layout.ID}, nil
	case "internal.terminal.foreground":
		var command struct {
			TerminalID uuid.UUID        `json:"terminal_id"`
			Name       string           `json:"name"`
			Process    *goagent.Process `json:"process,omitempty"`
		}
		if err := json.Unmarshal(raw, &command); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		if command.Process != nil {
			return s.applyForeground(command.TerminalID, *command.Process), nil
		}
		return s.applyForeground(command.TerminalID, goagent.Process{Name: command.Name}), nil
	case "workspace.create":
		id := s.model.CreateWorkspace("")
		return map[string]any{"type": "workspace_created", "workspace_id": id}, nil

	case "workspace.ensure":
		id := s.model.EnsureWorkspace()
		return map[string]any{"type": "workspace_created", "workspace_id": id}, nil

	case "workspace.new":
		var c struct {
			CWD string `json:"cwd"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		if c.CWD != "" {
			info, err := os.Stat(c.CWD)
			if err != nil {
				return fail("INVALID_DIRECTORY", err)
			}
			if !filepath.IsAbs(c.CWD) || !info.IsDir() {
				return fail("INVALID_DIRECTORY", errors.New("cwd must be an absolute directory"))
			}
		}
		wid := s.model.CreateWorkspace("")
		_, paneID, err := s.model.CreateTab(wid, "", false)
		if err != nil {
			return fail("WORKSPACE_CREATE_FAILED", err)
		}
		if _, err := s.spawnInPane(paneID, "", nil, s.defaultTerminalSize(), c.CWD); err != nil {
			return fail("TERMINAL_SPAWN_FAILED", err)
		}
		return map[string]any{"type": "workspace_created", "workspace_id": wid}, nil

	case "workspace.activate":
		var c struct {
			WorkspaceID *uuid.UUID `json:"workspace_id"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		id, err := s.model.ResolveWorkspace(c.WorkspaceID)
		if err != nil {
			return fail("WORKSPACE_NOT_FOUND", err)
		}
		if err := s.model.ActivateWorkspace(id); err != nil {
			return fail("WORKSPACE_NOT_FOUND", err)
		}
		return map[string]any{"type": "workspace_activated", "workspace_id": id}, nil

	case "workspace.rename":
		var c struct {
			WorkspaceID *uuid.UUID `json:"workspace_id"`
			Title       string     `json:"title"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		id, err := s.model.ResolveWorkspace(c.WorkspaceID)
		if err != nil {
			return fail("WORKSPACE_NOT_FOUND", err)
		}
		if err := s.model.RenameWorkspace(id, c.Title); err != nil {
			return fail("WORKSPACE_NOT_FOUND", err)
		}
		return map[string]any{"type": "workspace_renamed", "workspace_id": id}, nil

	case "workspace.set_default_cwd":
		var c struct {
			WorkspaceID *uuid.UUID `json:"workspace_id"`
			CWD         string     `json:"cwd"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		id, err := s.model.ResolveWorkspace(c.WorkspaceID)
		if err != nil {
			return fail("WORKSPACE_NOT_FOUND", err)
		}
		if err := s.model.SetWorkspaceDefaultCWD(id, c.CWD); err != nil {
			return fail("WORKSPACE_NOT_FOUND", err)
		}
		return map[string]any{"type": "none"}, nil

	case "workspace.reorder":
		var c struct {
			WorkspaceID *uuid.UUID `json:"workspace_id"`
			Index       int        `json:"index"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		id, err := s.model.ResolveWorkspace(c.WorkspaceID)
		if err != nil {
			return fail("WORKSPACE_NOT_FOUND", err)
		}
		if err := s.model.ReorderWorkspace(id, c.Index); err != nil {
			return fail("WORKSPACE_NOT_FOUND", err)
		}
		return map[string]any{"type": "none"}, nil

	case "workspace.close", "workspace.delete":
		var c struct {
			WorkspaceID *uuid.UUID `json:"workspace_id"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		id, err := s.model.ResolveWorkspace(c.WorkspaceID)
		if err != nil {
			return fail("WORKSPACE_NOT_FOUND", err)
		}
		terms, err := s.model.CloseWorkspace(id)
		if err != nil {
			return fail("WORKSPACE_NOT_FOUND", err)
		}
		for _, tid := range terms {
			s.removeTerminal(tid)
		}
		return map[string]any{"type": "workspace_closed", "workspace_id": id}, nil

	case "tab.new", "tab.new_in_workspace":
		var c struct {
			WorkspaceID *uuid.UUID `json:"workspace_id"`
			PaneID      *uuid.UUID `json:"pane_id"`
			Title       *string    `json:"title"`
			CWD         string     `json:"cwd"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		wid, err := s.model.ResolveWorkspace(c.WorkspaceID)
		if err != nil {
			return fail("WORKSPACE_NOT_FOUND", err)
		}
		cwd := c.CWD
		if cwd != "" && !filepath.IsAbs(cwd) {
			return fail("INVALID_COMMAND", errors.New("cwd must be absolute"))
		}
		if c.PaneID != nil {
			if _, _, err := s.model.ResolvePane(c.PaneID); err != nil {
				return fail("PANE_NOT_FOUND", err)
			}
		}
		if defCWD := existingAbsoluteDir(s.model.WorkspaceDefaultCWD(wid)); defCWD != "" {
			cwd = defCWD
		} else if c.PaneID != nil {
			cwd = s.currentPaneDirectory(*c.PaneID, cwd)
		} else if source, ok := s.model.WorkspaceActivePane(wid); ok {
			cwd = s.currentPaneDirectory(source, cwd)
		}
		title := ""
		pinned := false
		if c.Title != nil {
			title = *c.Title
			pinned = true
		}
		selection := s.model.Dump()
		tabID, paneID, err := s.model.CreateTab(wid, title, pinned)
		if err != nil {
			return fail("TAB_CREATE_FAILED", err)
		}
		if _, err := s.spawnInPane(paneID, "", nil, s.defaultTerminalSize(), cwd); err != nil {
			_, _ = s.model.CloseTab(tabID)
			s.restoreCreationSelection(selection)
			return fail("TERMINAL_SPAWN_FAILED", err)
		}
		return map[string]any{"type": "tab_created", "tab_id": tabID}, nil

	case "tab.rename":
		var c struct {
			TabID *uuid.UUID `json:"tab_id"`
			Title string     `json:"title"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		id, err := s.model.ResolveTab(c.TabID, nil)
		if err != nil {
			return fail("TAB_NOT_FOUND", err)
		}
		if err := s.model.RenameTab(id, c.Title); err != nil {
			return fail("TAB_NOT_FOUND", err)
		}
		return map[string]any{"type": "tab_renamed", "tab_id": id}, nil

	case "tab.activate":
		var c struct {
			TabID *uuid.UUID `json:"tab_id"`
			Index *int       `json:"index"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		id, err := s.model.ResolveTab(c.TabID, c.Index)
		if err != nil {
			return fail("TAB_NOT_FOUND", err)
		}
		if err := s.model.ActivateTab(id); err != nil {
			return fail("TAB_NOT_FOUND", err)
		}
		return map[string]any{"type": "tab_activated", "tab_id": id}, nil

	case "tab.close":
		var c struct {
			TabID *uuid.UUID `json:"tab_id"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		id, err := s.model.ResolveTab(c.TabID, nil)
		if err != nil {
			return fail("TAB_NOT_FOUND", err)
		}
		terms, err := s.model.CloseTab(id)
		if err != nil {
			return fail("TAB_NOT_FOUND", err)
		}
		for _, tid := range terms {
			s.removeTerminal(tid)
		}
		return map[string]any{"type": "tab_closed", "tab_id": id}, nil

	case "tab.move_to_workspace":
		var c struct {
			TabID       uuid.UUID `json:"tab_id"`
			WorkspaceID uuid.UUID `json:"workspace_id"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		if err := s.model.MoveTab(c.TabID, c.WorkspaceID); err != nil {
			return fail("TAB_MOVE_FAILED", err)
		}
		return map[string]any{"type": "tab_moved_to_workspace", "tab_id": c.TabID, "workspace_id": c.WorkspaceID}, nil

	case "pane.cwd":
		var c struct {
			PaneID *uuid.UUID `json:"pane_id"`
			CWD    string     `json:"cwd"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		_, pid, err := s.model.ResolvePane(c.PaneID)
		if err != nil {
			return fail("PANE_NOT_FOUND", err)
		}
		cwd := c.CWD
		if cwd != "" && !filepath.IsAbs(cwd) {
			cwd = ""
		}
		return map[string]any{"type": "pane_cwd", "pane_id": pid, "cwd": s.currentPaneDirectory(pid, cwd)}, nil

	case "pane.split":
		var c struct {
			PaneID    *uuid.UUID `json:"pane_id"`
			Direction string     `json:"direction"`
			CWD       string     `json:"cwd"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		_, pid, err := s.model.ResolvePane(c.PaneID)
		if err != nil {
			return fail("PANE_NOT_FOUND", err)
		}
		cwd := c.CWD
		if cwd != "" && !filepath.IsAbs(cwd) {
			return fail("INVALID_COMMAND", errors.New("cwd must be absolute"))
		}
		cwd = s.currentPaneDirectory(pid, cwd)
		selection := s.model.Dump()
		newPane, err := s.model.SplitPane(pid, c.Direction)
		if err != nil {
			return fail("PANE_SPLIT_FAILED", err)
		}
		if _, err := s.spawnInPane(newPane, "", nil, s.defaultTerminalSize(), cwd); err != nil {
			_, _ = s.model.ClosePane(newPane)
			s.restoreCreationSelection(selection)
			return fail("TERMINAL_SPAWN_FAILED", err)
		}
		return map[string]any{"type": "pane_created", "pane_id": newPane}, nil

	case "pane.close":
		var c struct {
			PaneID *uuid.UUID `json:"pane_id"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		_, pid, err := s.model.ResolvePane(c.PaneID)
		if err != nil {
			return fail("PANE_NOT_FOUND", err)
		}
		terms, err := s.model.ClosePane(pid)
		if err != nil {
			return fail("PANE_CLOSE_FAILED", err)
		}
		for _, tid := range terms {
			s.removeTerminal(tid)
		}
		return map[string]any{"type": "pane_closed", "pane_id": pid}, nil

	case "pane.focus":
		var c struct {
			PaneID    *uuid.UUID `json:"pane_id"`
			Direction *string    `json:"direction"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		tabID, pid, err := s.model.ResolvePane(c.PaneID)
		if err != nil {
			return fail("PANE_NOT_FOUND", err)
		}
		if c.Direction != nil {
			target, ok := s.model.DirectionalPane(tabID, pid, *c.Direction)
			if !ok {
				return fail("FOCUS_TARGET_NOT_FOUND", errors.New("no pane is available in the requested direction"))
			}
			pid = target
		}
		if err := s.model.FocusPane(pid); err != nil {
			return fail("PANE_NOT_FOUND", err)
		}
		return map[string]any{"type": "pane_focused", "pane_id": pid}, nil

	case "pane.resize":
		var c struct {
			PaneID *uuid.UUID `json:"pane_id"`
			Ratio  float32    `json:"ratio"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		if c.Ratio < 0.05 || c.Ratio > 0.95 {
			return fail("INVALID_SPLIT", errors.New("split ratio must be between 0.05 and 0.95"))
		}
		_, pid, err := s.model.ResolvePane(c.PaneID)
		if err != nil {
			return fail("PANE_NOT_FOUND", err)
		}
		if err := s.model.ResizePane(pid, c.Ratio); err != nil {
			return fail("PANE_RESIZE_FAILED", err)
		}
		return map[string]any{"type": "pane_resized", "pane_id": pid, "ratio": c.Ratio}, nil

	case "pane.resize_split":
		var c struct {
			TabID uuid.UUID `json:"tab_id"`
			Path  []bool    `json:"path"`
			Ratio *float32  `json:"ratio"`
			Delta *float32  `json:"delta"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		if (c.Ratio == nil) == (c.Delta == nil) {
			return fail("INVALID_SPLIT", errors.New("specify either ratio or delta"))
		}
		var err error
		if c.Delta != nil {
			if *c.Delta < -1 || *c.Delta > 1 {
				return fail("INVALID_SPLIT", errors.New("split delta must be between -1 and 1"))
			}
			err = s.model.AdjustSplit(c.TabID, c.Path, *c.Delta)
		} else {
			if *c.Ratio < 0.05 || *c.Ratio > 0.95 {
				return fail("INVALID_SPLIT", errors.New("split ratio must be between 0.05 and 0.95"))
			}
			err = s.model.ResizeSplit(c.TabID, c.Path, *c.Ratio)
		}
		if err != nil {
			return fail("PANE_RESIZE_FAILED", err)
		}
		return map[string]any{"type": "none"}, nil

	case "pane.move_to_workspace":
		var c struct {
			PaneID      *uuid.UUID `json:"pane_id"`
			WorkspaceID uuid.UUID  `json:"workspace_id"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		_, pid, err := s.model.ResolvePane(c.PaneID)
		if err != nil {
			return fail("PANE_NOT_FOUND", err)
		}
		move, moved, err := s.model.MovePaneToWorkspace(pid, c.WorkspaceID)
		if err != nil {
			return fail("PANE_MOVE_FAILED", err)
		}
		if !moved {
			return map[string]any{"type": "none"}, nil
		}
		return map[string]any{
			"type":         "none",
			"pane_id":      pid,
			"tab_id":       move.TargetTabID,
			"workspace_id": c.WorkspaceID,
		}, nil

	case "pane.promote_to_tab":
		var c struct {
			PaneID *uuid.UUID `json:"pane_id"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		_, pid, err := s.model.ResolvePane(c.PaneID)
		if err != nil {
			return fail("PANE_NOT_FOUND", err)
		}
		move, moved, err := s.model.PromotePaneToTab(pid)
		if err != nil {
			return fail("PANE_MOVE_FAILED", err)
		}
		if !moved {
			return map[string]any{"type": "none"}, nil
		}
		return map[string]any{"type": "tab_created", "tab_id": move.TargetTabID}, nil

	case "pane.agent_rename":
		var c struct {
			PaneID *uuid.UUID `json:"pane_id"`
			Label  string     `json:"label"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		_, pid, err := s.model.ResolvePane(c.PaneID)
		if err != nil {
			return fail("PANE_NOT_FOUND", err)
		}
		if err := s.model.RenameAgent(pid, c.Label); err != nil {
			return fail("AGENT_NOT_FOUND", err)
		}
		return map[string]any{"type": "none"}, nil

	case "surface.replace":
		var c struct {
			PaneID *uuid.UUID `json:"pane_id"`
			Kind   string     `json:"kind"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		if c.Kind != "empty" {
			return fail("SURFACE_NOT_AVAILABLE", errors.New("only EmptySurface is implemented"))
		}
		_, pid, err := s.model.ResolvePane(c.PaneID)
		if err != nil {
			return fail("PANE_NOT_FOUND", err)
		}
		surfaceID, oldTerminal, err := s.model.ReplaceSurfaceEmpty(pid)
		if err != nil {
			return fail("PANE_NOT_FOUND", err)
		}
		if oldTerminal != nil {
			s.removeTerminal(*oldTerminal)
		}
		return map[string]any{"type": "surface_replaced", "surface_id": surfaceID}, nil

	case "terminal.spawn":
		var c struct {
			PaneID  *uuid.UUID `json:"pane_id"`
			Program string     `json:"program"`
			Args    []string   `json:"args"`
			Columns int        `json:"columns"`
			Lines   int        `json:"lines"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		if c.Columns == 0 {
			c.Columns = s.Config.Terminal.DefaultColumns
		}
		if c.Lines == 0 {
			c.Lines = s.Config.Terminal.DefaultLines
		}
		_, paneID, err := s.model.ResolvePane(c.PaneID)
		if err != nil {
			wid := s.model.EnsureWorkspace()
			_, paneID, err = s.model.CreateTab(wid, "", false)
			if err != nil {
				return fail("PANE_NOT_FOUND", err)
			}
		}
		t, err := s.spawnInPane(paneID, c.Program, c.Args, goprotocol.TerminalSize{Columns: c.Columns, Lines: c.Lines})
		if err != nil {
			return fail("TERMINAL_SPAWN_FAILED", err)
		}
		return map[string]any{"type": "terminal_spawned", "terminal_id": t.ID}, nil

	case "terminal.scroll":
		var c struct {
			TerminalID *uuid.UUID `json:"terminal_id"`
			PaneID     *uuid.UUID `json:"pane_id"`
			Lines      int        `json:"lines"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		id, err := s.resolveTerminal(c.TerminalID, c.PaneID)
		if err != nil {
			return fail("TERMINAL_NOT_FOUND", err)
		}
		return map[string]any{"type": "terminal_scrolled", "terminal_id": id, "lines": c.Lines}, nil

	case "terminal.set_viewport_position":
		var c struct {
			TerminalID *uuid.UUID `json:"terminal_id"`
			PaneID     *uuid.UUID `json:"pane_id"`
			Target     int64      `json:"target"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fail("INVALID_COMMAND", err)
		}
		id, err := s.resolveTerminal(c.TerminalID, c.PaneID)
		if err != nil {
			return fail("TERMINAL_NOT_FOUND", err)
		}
		return map[string]any{"type": "terminal_viewport_position_set", "terminal_id": id, "target": c.Target}, nil

	default:
		return nil, &goprotocol.RPCError{Code: "UNSUPPORTED_COMMAND", Message: "Go server does not implement command " + kind + " yet"}
	}
}

func (s *Server) resolveTerminal(terminalID, paneID *uuid.UUID) (uuid.UUID, error) {
	if terminalID != nil {
		if _, ok := s.registry.Get(*terminalID); ok {
			return *terminalID, nil
		}
		return uuid.Nil, errors.New("terminal not found")
	}
	if paneID != nil {
		if id, ok := s.model.TerminalForPane(*paneID); ok {
			if _, exists := s.registry.Get(id); exists {
				return id, nil
			}
		}
		return uuid.Nil, errors.New("terminal not found")
	}
	_, pid, err := s.model.ResolvePane(nil)
	if err != nil {
		return uuid.Nil, err
	}
	if id, ok := s.model.TerminalForPane(pid); ok {
		if _, exists := s.registry.Get(id); exists {
			return id, nil
		}
	}
	return uuid.Nil, errors.New("terminal not found")
}

// Restore only selection after removing a failed creation; keep live terminal
// metadata and output accumulated during the spawn attempt.
func (s *Server) restoreCreationSelection(before gomodel.StateDump) {
	for _, workspace := range before.Workspaces {
		for _, tab := range workspace.Tabs {
			_ = s.model.FocusPane(tab.ActivePane)
		}
		if workspace.ActiveTab != nil {
			_ = s.model.ActivateTab(*workspace.ActiveTab)
		}
	}
	if before.ActiveWorkspace != nil {
		_ = s.model.ActivateWorkspace(*before.ActiveWorkspace)
	}
}

func existingAbsoluteDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" || !filepath.IsAbs(dir) {
		return ""
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return ""
	}
	return filepath.Clean(dir)
}

func (s *Server) currentPaneDirectory(paneID uuid.UUID, reported string) string {
	if id, ok := s.model.TerminalForPane(paneID); ok {
		if term, exists := s.registry.Get(id); exists {
			if cwd := term.CurrentDirectory(); cwd != "" {
				return cwd
			}
		}
	}
	if reported != "" {
		return reported
	}
	return s.model.PaneCWD(paneID)
}

func (s *Server) spawnInPane(paneID uuid.UUID, program string, args []string, size goprotocol.TerminalSize, inheritedDir ...string) (*goterminalRef, error) {
	cwd := s.model.PaneCWD(paneID)
	if len(inheritedDir) > 0 && inheritedDir[0] != "" {
		cwd = inheritedDir[0]
	}
	if cwd == "" {
		if workspaceID, ok := s.model.PaneWorkspace(paneID); ok {
			cwd = s.model.WorkspaceActiveCWD(workspaceID)
		}
	}
	if cwd == "" {
		cwd = s.Config.DefaultCWD()
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	if program == "" {
		program = s.Config.Shell.Program
		args = append([]string(nil), s.Config.Shell.Args...)
	}
	oldID, hadOld := s.model.TerminalForPane(paneID)
	var oldSock string
	if hadOld {
		if oldTerm, ok := s.registry.Get(oldID); ok {
			oldSock = oldTerm.SupervisorSocket()
		}
	}
	var t *goterminal.Terminal
	var err error
	if s.supervisorEnabled() {
		// A preserved server may still be attached to a pre-update supervisor
		// whose binary was replaced on disk, or may have deferred starting the
		// current generation while resuming legacy panes. Materialize/refresh
		// before creating new shells.
		if refreshErr := s.refreshSupervisorGeneration(); refreshErr != nil {
			return nil, refreshErr
		}
		// The supervisor keys terminals by pane id, so a server restarted after an
		// upgrade resumes the program instead of starting a new shell.
		t, _, err = s.registry.SpawnSupervisedPane(paneID, program, args, size, cwd, false)
	} else {
		t, err = s.registry.SpawnWithDir(program, args, size, cwd)
	}
	if err != nil {
		return nil, err
	}
	processName := strings.TrimLeft(filepath.Base(program), "-")
	cmdline := append([]string{program}, args...)
	meta := gomodel.TerminalMeta{
		TerminalID: t.ID, SessionID: uuid.New(), Program: program, Args: append([]string(nil), args...),
		Size: t.Size(), ProcessName: processName, CWD: cwd,
		Agent: s.agentRegistry.Detect(goagent.Process{Name: processName, Args: cmdline}),
	}
	if err := s.model.InstallTerminal(paneID, meta); err != nil {
		s.removeTerminal(t.ID)
		return nil, err
	}

	// Replace transaction order matters: once the model points at the new
	// terminal, an Exit from the retired worker can no longer auto-close this
	// pane out from under the replacement. A supervised terminal is keyed by pane
	// id, so a resumed terminal is the same object and must not be removed.
	if hadOld && oldID != t.ID {
		s.removeTerminal(oldID)
	}
	if oldSock != "" && oldSock != t.SupervisorSocket() {
		s.maybeReapLegacySupervisor(oldSock)
	}

	return s.watchTerminal(t, paneID, meta)
}

func (s *Server) watchTerminal(t *goterminal.Terminal, paneID uuid.UUID, meta gomodel.TerminalMeta) (*goterminalRef, error) {
	if meta.Agent != nil {
		s.emitEvent(map[string]any{
			"type":        "agent_started",
			"terminal_id": t.ID,
			"pane_id":     paneID,
			"kind":        meta.Agent.Kind,
		})
	}

	ch, done, cancel := t.Subscribe()
	replay := t.Replay()
	var replayLast uint64
	for _, ev := range replay {
		if ev.Seq > replayLast {
			replayLast = ev.Seq
		}
	}
	if len(replay) > 0 && replay[len(replay)-1].Kind == goprotocol.ExitEvent {
		s.handleTerminalLifecycleEvent(t, paneID, meta, replay[len(replay)-1])
		cancel()
		return &goterminalRef{ID: t.ID}, nil
	}

	go func(lastSeq uint64) {
		defer cancel()
		for {
			select {
			case ev := <-ch:
				if ev.Seq <= lastSeq {
					continue
				}
				lastSeq = ev.Seq
				if s.handleTerminalLifecycleEvent(t, paneID, meta, ev) {
					return
				}
			case <-done:
				return
			}
		}
	}(replayLast)
	return &goterminalRef{ID: t.ID}, nil
}

func (s *Server) handleTerminalLifecycleEvent(term *goterminal.Terminal, paneID uuid.UUID, meta gomodel.TerminalMeta, ev goprotocol.TerminalEvent) bool {
	terminalID := term.ID
	switch ev.Kind {
	case goprotocol.OutputEvent:
		s.emitEvent(map[string]any{"type": "terminal_output_changed", "terminal_id": terminalID})
	case goprotocol.ResizeEvent:
		s.emitEvent(map[string]any{
			"type": "terminal_resized", "terminal_id": terminalID,
			"columns": ev.Size.Columns, "lines": ev.Size.Lines,
		})
	case goprotocol.ExitEvent:
		if _, live := s.registry.Get(terminalID); !live {
			// A terminal removed from the registry was retired by an explicit
			// replacement; its Exit must not close the pane that owns the successor.
			return true
		}
		s.model.SetTerminalExit(terminalID, ev.Code)
		exitCode := any(nil)
		if ev.Code != nil {
			exitCode = *ev.Code
		}
		s.emitEvent(map[string]any{
			"type": "terminal_exited", "terminal_id": terminalID, "exit_code": exitCode,
		})
		if meta.Agent != nil {
			s.emitEvent(map[string]any{
				"type": "agent_stopped", "terminal_id": terminalID,
				"pane_id": paneID, "kind": meta.Agent.Kind,
			})
		}
		s.model.AutoCloseExitedTerminal(terminalID)
		s.broadcastSnapshot()
		if sock := term.SupervisorSocket(); sock != "" {
			s.maybeReapLegacySupervisor(sock, terminalID)
		}
		return true
	}
	return false
}

func (s *Server) removeTerminal(id uuid.UUID) {
	var sock string
	if t, ok := s.registry.Get(id); ok {
		sock = t.SupervisorSocket()
	}
	s.registry.Remove(id)
	if sock != "" {
		s.maybeReapLegacySupervisor(sock)
	}
}

type goterminalRef struct{ ID uuid.UUID }

func (s *Server) defaultTerminalSize() goprotocol.TerminalSize {
	return goprotocol.TerminalSize{
		Columns: s.Config.Terminal.DefaultColumns,
		Lines:   s.Config.Terminal.DefaultLines,
	}.Normalized()
}
