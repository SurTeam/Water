package goui

import (
	"fmt"
	"image"
	"math"
	"reflect"
	"strings"
	"time"

	"gioui.org/io/key"
	"gioui.org/widget"
	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/govt"
	"github.com/google/uuid"
	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/exp/textinput"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
	"golang.design/x/clipboard"
)

func selectionBoundaryAt(pane nativePane, p image.Point) (col, row int) {
	col = int(math.Floor(float64(p.X-pane.rect.Min.X)/float64(max(1, pane.cw)) + .5))
	col = min(max(0, col), pane.rect.Dx()/max(1, pane.cw))
	row = int(math.Floor(float64(p.Y-pane.rect.Min.Y) / float64(max(1, pane.lh))))
	row = min(max(0, row), max(0, pane.rect.Dy()/max(1, pane.lh)-1))
	if pane.term != nil && col > 0 {
		pane.term.mu.RLock()
		rows := pane.term.snapshot.RowsData
		if row < len(rows) {
			cells := rows[row].Cells
			if col < len(cells) && cells[col-1].Width == 2 && cells[col].Width == 0 {
				midpoint := pane.rect.Min.X + col*pane.cw
				if p.X < midpoint {
					col--
				} else {
					col++
				}
			}
		}
		pane.term.mu.RUnlock()
	}
	return
}

func (w *EbitengineWindow) pointerDown(c *WorkspaceClient, p image.Point, count int, shift ...bool) bool {
	w.composer.Confirm()
	c.layoutMu.Lock()
	defer c.layoutMu.Unlock()
	w.pressed = nil
	w.drag = nil
	// Border hit testing is independent of content and native decorations.
	edges := windowResizeEdges(p, w.size, w.dp(windowResizeBorderDP), w.dp(windowResizeCornerDP))
	if edges != 0 && !ebiten.IsWindowMaximized() {
		x, y := ebiten.WindowPosition()
		width, height := ebiten.WindowSize()
		w.drag = &nativeDrag{start: p, windowX: x, windowY: y, width: width, height: height, edges: edges}
		return true
	}
	for i := len(c.hitRegions) - 1; i >= 0; i-- {
		h := c.hitRegions[i]
		if !p.In(h.Rect) {
			continue
		}
		if w.contextMenu != nil && h.Kind != hitContextMenuAction {
			w.contextMenu = nil
		}
		if w.chatMenu != nil && h.Kind != hitChatMenuItem && h.Kind != hitChatOption {
			w.chatMenu = nil
		}
		w.pressed = &h
		switch h.Kind {
		case hitTitlebar:
			if count == 2 {
				w.toggleMaximize()
				w.pressed = nil
				return true
			}
			if ebiten.IsWindowMaximized() && titlebarDragSuppressed() {
				return true
			}
			x, y := ebiten.WindowPosition()
			w.drag = &nativeDrag{kind: hitTitlebar, start: p, windowX: x, windowY: y}
		case hitDivider:
			if s, ok := w.view(c).splits[h.Label]; ok {
				w.drag = &nativeDrag{kind: hitDivider, hit: h, split: s, start: p}
			}
		case hitSidebarResize:
			w.drag = &nativeDrag{kind: hitSidebarResize, hit: h, start: p, sidebarWidth: w.view(c).sidebarWidth}
		case hitSidebarSectionResize:
			w.drag = &nativeDrag{kind: hitSidebarSectionResize, hit: h, start: p, sidebarAgentsRatio: w.effectiveSidebarAgentsRatio()}
		case hitChatResize:
			w.drag = &nativeDrag{kind: hitChatResize, hit: h, start: p, chatWidth: w.currentChatWidth()}
		case hitChatField:
			if w.chatSessionActive(c) {
				w.chatFocused = true
			}
			w.chatMenu = nil
			w.contextMenu = nil
			w.view(c).remoteFocused = false
			return true
		case hitWorkspace:
			if count == 2 {
				if view := w.connectionView(nativeUUID(h.Label)); view != nil {
					w.multi.ActivateConnection(nativeUUID(h.Label))
					w.openRename(view, "workspace", h.ID)
				}
				w.pressed = nil
				return true
			}
			w.drag = &nativeDrag{kind: hitWorkspace, hit: h, start: p}
		case hitTab:
			if count == 2 {
				w.openRename(c, "tab", h.ID)
				w.pressed = nil
				return true
			}
		case hitPane:
			pane, ok := w.view(c).panes[h.ID]
			if !ok {
				return false
			}
			if h.Label != "agent-pty" {
				_ = c.session.DispatchAsync(map[string]any{"type": "pane.focus", "pane_id": h.ID})
			}
			w.view(c).remoteFocused = false
			w.chatFocused = false
			w.chatMenu = nil
			w.contextMenu = nil
			col, row := (p.X-pane.rect.Min.X)/pane.cw, (p.Y-pane.rect.Min.Y)/pane.lh
			pane.term.mu.RLock()
			uri := hyperlinkURIAt(pane.term.snapshot, col, row)
			pane.term.mu.RUnlock()
			cfg := c.currentConfig()
			extend := ebiten.IsKeyPressed(ebiten.KeyShift) || (len(shift) > 0 && shift[0])
			if count == 1 && !extend && cfg.Terminal.Hyperlinks && uri != "" && (!cfg.Terminal.HyperlinkCommandClick || ebiten.IsKeyPressed(ebiten.KeyMeta) || ebiten.IsKeyPressed(ebiten.KeyControl)) {
				w.drag = &nativeDrag{kind: hitPane, pane: pane, start: p, hyperlink: uri}
				return true
			}
			selecting := false
			if (extend || !w.terminalMouse(pane, p, govt.MouseDown, govt.MouseLeft)) && cfg.Features.Selection {
				selecting = count == 1 || extend
				if selecting && pane.term.input.OnSelectionBoundaryStart != nil {
					boundary, line := selectionBoundaryAt(pane, p)
					pane.term.input.OnSelectionBoundaryStart(boundary, line, extend)
				} else if pane.term.input.OnSelectionStart != nil {
					pane.term.input.OnSelectionStart(col, row, count)
				}
			}
			w.drag = &nativeDrag{kind: hitPane, pane: pane, start: p, selecting: selecting}
		case hitRemoteField:
			w.view(c).remoteFocused = true
		case hitSettingsControl:
			if h.Label == "scroll:thumb" || h.Label == "scroll:track" {
				v := w.view(c)
				grab := p.Y - v.settingsThumb.Min.Y
				if h.Label == "scroll:track" {
					direction := 1.0
					if p.Y < v.settingsThumb.Min.Y {
						direction = -1
					}
					v.settingsOffset = settingsScrollClamp(v.settingsOffset+direction*float64(v.settingsViewport.Dy()), v.settingsContentHeight, v.settingsViewport.Dy())
					v.settingsThumb = settingsScrollThumb(v.settingsTrack, v.settingsContentHeight, v.settingsViewport.Dy(), w.dp(24), v.settingsOffset)
					w.pressed = nil
					return true
				}
				w.drag = &nativeDrag{kind: hitSettingsControl, hit: h, start: image.Pt(0, grab)}
				w.pressed = nil
				return true
			}
			if c.settings.saving {
				return true
			}
			if strings.HasPrefix(h.Label, "field:") {
				if (c.ServerPanelState().WebVisible || c.settings.group == settingsGroupWeb) && (h.Label == "field:Web.TLSCertFile" || h.Label == "field:Web.TLSKeyFile") {
					c.settings.focus = -1
					return true
				}
				for i := range c.settings.fields {
					f := &c.settings.fields[i]
					if h.Label == "field:"+f.group+"."+f.name {
						c.settings.focus = i
						c.settings.requestFocus = false
						if f.kind != reflect.Bool {
							pos := w.fieldCaretAt(c, h.Rect, &f.editor, p.X)
							_, anchor := f.editor.Selection()
							if !ebiten.IsKeyPressed(ebiten.KeyShift) {
								anchor = pos
							}
							f.editor.SetCaret(pos, anchor)
							w.drag = &nativeDrag{kind: hitSettingsControl, hit: h, editor: &f.editor}
						}
						break
					}
				}
			}
		}
		return true
	}
	return false
}

// Match mouse insertion positions to the same proportional font used to draw fields.
func (w *EbitengineWindow) fieldCaretAt(c *WorkspaceClient, r image.Rectangle, editor *widget.Editor, x int) int {
	cfg := c.currentConfig()
	face := w.fonts.face(cfg.UI.UIFontFamily, float64(w.dp(float64(cfg.UI.UIFontSize))), false, false, false)
	value := []rune(editor.Text())
	x -= r.Min.X + w.dp(10)
	if w.fieldEditor == editor {
		x += int(w.fieldScroll)
	}
	previous := 0.0
	for i := 1; i <= len(value); i++ {
		width, _ := text.Measure(string(value[:i]), face, 0)
		if float64(x) < (previous+width)/2 {
			return i - 1
		}
		previous = width
	}
	return len(value)
}

func (w *EbitengineWindow) pointerMove(c *WorkspaceClient, p image.Point) {
	d := w.drag
	if d == nil {
		return
	}
	if d.edges != 0 {
		currentX, currentY := ebiten.WindowPosition()
		dx, dy := currentX-d.windowX+int(float64(p.X-d.start.X)/w.scale), currentY-d.windowY+int(float64(p.Y-d.start.Y)/w.scale)
		x, y, width, height := d.windowX, d.windowY, d.width, d.height
		if d.edges&1 != 0 {
			width -= dx
			x += dx
		}
		if d.edges&2 != 0 {
			width += dx
		}
		if d.edges&4 != 0 {
			height -= dy
			y += dy
		}
		if d.edges&8 != 0 {
			height += dy
		}
		minimum := w.MinimumWindowSize()
		minW, minH := minimum.X, minimum.Y
		if width < minW {
			if d.edges&1 != 0 {
				x -= minW - width
			}
			width = minW
		}
		if height < minH {
			if d.edges&4 != 0 {
				y -= minH - height
			}
			height = minH
		}
		currentW, currentH := ebiten.WindowSize()
		if x != currentX || y != currentY {
			ebiten.SetWindowPosition(x, y)
		}
		if width != currentW || height != currentH {
			ebiten.SetWindowSize(width, height)
		}
		w.invalidateOutput()
		return
	}
	switch d.kind {
	case hitWorkspace:
		delta := p.Sub(d.start)
		d.moved = d.moved || delta.X*delta.X+delta.Y*delta.Y > w.dp(5)*w.dp(5)
	case hitSettingsControl:
		if strings.HasPrefix(d.hit.Label, "scroll:") {
			if c.settings.visible {
				w.settingsScrollPointer(c, p.Y-d.start.Y)
			}
			return
		}
		if d.editor != nil {
			_, anchor := d.editor.Selection()
			d.editor.SetCaret(w.fieldCaretAt(c, d.hit.Rect, d.editor, p.X), anchor)
		}
	case hitSidebarResize:
		cfg := c.currentConfig()
		width := d.sidebarWidth + float32(float64(p.X-d.start.X)/w.scale)
		clamped := min(cfg.UI.SidebarMaxWidth, max(cfg.UI.SidebarMinWidth, width))
		w.sidebarWidthOverride = clamped
		w.view(c).sidebarWidth = clamped
	case hitSidebarSectionResize:
		avail := max(1, w.sidebarBodyRect.Dy()-w.sidebarSectionSepGap)
		agentsH := w.sidebarBodyRect.Max.Y - p.Y - w.sidebarSectionSepGap/2
		ratio := float64(agentsH) / float64(avail)
		w.sidebarAgentsRatio = min(maxSidebarAgentsRatio, max(minSidebarAgentsRatio, ratio))
	case hitChatResize:
		width := d.chatWidth - float32(float64(p.X-d.start.X)/w.scale)
		w.chatWidth = min(maxChatPanelWidth, max(minChatPanelWidth, width))
	case hitTitlebar:
		// Cursor coordinates are relative to the moving window. Convert back
		// to desktop coordinates each tick so a stationary cursor stays stable.
		x, y := ebiten.WindowPosition()
		ebiten.SetWindowPosition(x+int(float64(p.X-d.start.X)/w.scale), y+int(float64(p.Y-d.start.Y)/w.scale))
	case hitDivider:
		gap := w.dp(float64(c.currentConfig().UI.PaneMargin))
		span, pos := d.split.rect.Dx()-gap, p.X-d.split.rect.Min.X
		if d.split.vertical {
			span = d.split.rect.Dy() - gap
			pos = p.Y - d.split.rect.Min.Y
		}
		if span > 0 {
			d.split.ratio = min(.95, max(.05, float32(pos-gap/2)/float32(span)))
		}
	case hitPane:
		if !c.currentConfig().Features.Selection && d.hyperlink == "" {
			w.terminalMouse(d.pane, p, govt.MouseMove, govt.MouseLeft)
			return
		}
		if d.hyperlink != "" {
			return
		}
		if !d.selecting {
			w.terminalMouse(d.pane, p, govt.MouseMove, govt.MouseLeft)
			return
		}
		col, row := selectionBoundaryAt(d.pane, p)
		if p.Y < d.pane.rect.Min.Y || p.Y >= d.pane.rect.Max.Y {
			if d.pane.term.input.OnSelectionAutoScroll != nil {
				lines := 1
				if p.Y < d.pane.rect.Min.Y {
					lines = -1
				}
				d.pane.term.input.OnSelectionAutoScroll(col, min(max(0, row), max(0, d.pane.rect.Dy()/d.pane.lh-1)), lines)
			}
		} else if d.pane.term.input.OnSelectionMove != nil {
			d.pane.term.input.OnSelectionMove(col, row)
		}
	}
}

func (w *EbitengineWindow) pointerUp(c *WorkspaceClient, p image.Point) {
	d, h := w.drag, w.pressed
	w.drag = nil
	w.pressed = nil
	if d != nil {
		switch d.kind {
		case hitWorkspace:
			if d.moved {
				w.finishWorkspaceDrag(c, d, p)
			} else if p.In(d.hit.Rect) {
				if view := w.connectionView(nativeUUID(d.hit.Label)); view != nil {
					w.multi.ActivateConnection(nativeUUID(d.hit.Label))
					if view.session != nil {
						_ = view.session.DispatchAsync(map[string]any{"type": "workspace.activate", "workspace_id": d.hit.ID})
					}
				}
			}
			return
		case hitSidebarResize, hitSidebarSectionResize, hitChatResize:
			return
		case hitDivider:
			_ = c.session.DispatchAsync(map[string]any{"type": "pane.resize_split", "tab_id": d.split.tab, "path": d.split.path, "ratio": d.split.ratio})
			return
		case hitPane:
			if d.hyperlink != "" {
				col, row := (p.X-d.pane.rect.Min.X)/d.pane.cw, (p.Y-d.pane.rect.Min.Y)/d.pane.lh
				d.pane.term.mu.RLock()
				uri := hyperlinkURIAt(d.pane.term.snapshot, col, row)
				d.pane.term.mu.RUnlock()
				if uri == d.hyperlink {
					c.activateHyperlink(uri)
				}
				return
			}
			if d.selecting && d.pane.term.input.OnSelectionEnd != nil {
				col, row := selectionBoundaryAt(d.pane, p)
				d.pane.term.input.OnSelectionEnd(col, row)
			} else if !d.selecting {
				w.terminalMouse(d.pane, p, govt.MouseUp, govt.MouseLeft)
			}
			return
		default:
			return
		}
	}
	if h == nil || !p.In(h.Rect) {
		return
	}
	switch h.Kind {
	case hitWindowClose:
		w.closing = true
	case hitWindowMinimize:
		ebiten.MinimizeWindow()
	case hitWindowMaximize:
		w.toggleMaximize()
	case hitConnection:
		_, _, activate := c.connectionSnapshot()
		if activate != nil {
			activate(h.ID)
		}
	case hitDisconnectConnection:
		c.layoutMu.Lock()
		w.requestDisconnectConnection(c, h.ID)
		c.layoutMu.Unlock()
	case hitDisconnectConfirm:
		c.layoutMu.Lock()
		w.confirmDisconnectConnection(c)
		c.layoutMu.Unlock()
	case hitDisconnectCancel:
		c.layoutMu.Lock()
		w.disconnectConfirm = nil
		c.layoutMu.Unlock()
	case hitSidebarScrollUp:
		c.layoutMu.Lock()
		v := w.view(c)
		step := w.dp(60)
		switch h.Label {
		case "hosts":
			w.sidebarHostsScroll = max(0, w.sidebarHostsScroll-step)
			v.sidebarHostsScroll = w.sidebarHostsScroll
		case "workspaces":
			w.sidebarWorkspacesScroll = max(0, w.sidebarWorkspacesScroll-step)
			v.sidebarWorkspacesScroll = w.sidebarWorkspacesScroll
			v.sidebarScroll = w.sidebarWorkspacesScroll
		case "agents":
			w.sidebarAgentsScroll = max(0, w.sidebarAgentsScroll-step)
			v.sidebarAgentsScroll = w.sidebarAgentsScroll
		}
		c.layoutMu.Unlock()
	case hitSidebarScrollDown:
		c.layoutMu.Lock()
		v := w.view(c)
		step := w.dp(60)
		switch h.Label {
		case "hosts":
			maxS := max(0, v.sidebarHostsContentHeight-v.sidebarHostsRect.Dy())
			w.sidebarHostsScroll = min(maxS, w.sidebarHostsScroll+step)
			v.sidebarHostsScroll = w.sidebarHostsScroll
		case "workspaces":
			maxS := max(0, v.sidebarWorkspacesContentHeight-v.sidebarWorkspacesRect.Dy())
			w.sidebarWorkspacesScroll = min(maxS, w.sidebarWorkspacesScroll+step)
			v.sidebarWorkspacesScroll = w.sidebarWorkspacesScroll
			v.sidebarScroll = w.sidebarWorkspacesScroll
		case "agents":
			maxS := max(0, v.sidebarAgentsContentHeight-v.sidebarAgentsRect.Dy())
			w.sidebarAgentsScroll = min(maxS, w.sidebarAgentsScroll+step)
			v.sidebarAgentsScroll = w.sidebarAgentsScroll
		}
		c.layoutMu.Unlock()
	case hitTabScrollLeft:
		c.layoutMu.Lock()
		v := w.view(c)
		v.tabScroll = max(0, v.tabScroll-w.dp(120))
		c.layoutMu.Unlock()
	case hitTabScrollRight:
		c.layoutMu.Lock()
		v := w.view(c)
		v.tabScroll = min(v.tabMaxScroll, v.tabScroll+w.dp(120))
		c.layoutMu.Unlock()
	case hitWorkspace:
		view := w.connectionView(nativeUUID(h.Label))
		if view != nil {
			w.multi.ActivateConnection(nativeUUID(h.Label))
			_ = view.session.DispatchAsync(map[string]any{"type": "workspace.activate", "workspace_id": h.ID})
		}
	case hitAgent:
		w.activateAgent(c, *h)
	case hitRenameSave:
		w.submitRename(c)
	case hitRenameCancel:
		w.view(c).rename = nil
	case hitTab:
		c.mu.RLock()
		if c.state.ActiveWorkspace != nil {
			w.clearActiveAgentTab(*c.state.ActiveWorkspace)
		}
		c.mu.RUnlock()
		w.chatFocused = false
		_ = c.session.DispatchAsync(map[string]any{"type": "tab.activate", "tab_id": h.ID})
	case hitCloseWorkspaceConfirm:
		c.confirmWorkspaceClose()
	case hitCloseWorkspaceCancel:
		c.workspaceClose = nil
	case hitNewWorkspace:
		_ = c.session.DispatchAsync(map[string]any{"type": "workspace.new"})
	case hitNewTab:
		c.mu.RLock()
		if c.state.ActiveWorkspace != nil {
			w.clearActiveAgentTab(*c.state.ActiveWorkspace)
		}
		c.mu.RUnlock()
		w.chatFocused = false
		_ = c.session.DispatchAsync(c.creationCommand("tab.new"))
	case hitSplitRight:
		c.splitPane("right")
	case hitSplitDown:
		c.splitPane("down")
	case hitSettings:
		c.layoutMu.Lock()
		c.openSettings()
		w.view(c).settingsScroll = 0
		w.view(c).settingsOffset = 0
		c.layoutMu.Unlock()
	case hitNewRemote:
		c.connectionMu.Lock()
		c.remoteFormVisible = true
		c.remoteError = ""
		c.connectionMu.Unlock()
		w.view(c).remoteFocused = true
	case hitRemoteCancel:
		c.connectionMu.Lock()
		if c.remoteAuthReply != nil {
			select {
			case c.remoteAuthReply <- nil:
			default:
			}
			c.remoteAuthEditor.SetText("")
		}
		if !c.remoteConnecting {
			c.remoteFormVisible = false
			c.remoteError = ""
		}
		c.connectionMu.Unlock()
		w.view(c).remoteFocused = false
	case hitRemoteSubmit:
		w.connectRemote(c)
	case hitSettingsControl:
		if strings.HasPrefix(h.Label, "update:") {
			w.updateAction(strings.TrimPrefix(h.Label, "update:"))
		} else if !w.updateVisible {
			w.settingsAction(c, h.Label)
		}
	case hitHyperlinkConfirm:
		c.confirmHyperlink()
	case hitServerRestartConfirm:
		c.confirmServerRestart()
	case hitServerRestartCancel:
		c.dismissServerRestart()
	case hitHyperlinkCancel:
		c.hyperlinkMu.Lock()
		if c.hyperlinkPrompt != nil && !c.hyperlinkPrompt.Working {
			c.hyperlinkPrompt = nil
		}
		c.hyperlinkMu.Unlock()
	case hitSidebarHostFilter:
		w.sidebarHostFilter = h.ID
		w.sidebarWorkspacesScroll = 0
		w.sidebarAgentsScroll = 0
		v := w.view(c)
		v.sidebarScroll = 0
		v.sidebarWorkspacesScroll = 0
		v.sidebarAgentsScroll = 0
		w.chatFocused = false
		if h.ID != uuid.Nil {
			_, _, activate := c.connectionSnapshot()
			if activate != nil {
				activate(h.ID)
			}
		}
	case hitSidebarToggleWorkspaces:
		w.sidebarWorkspacesCollapsed = !w.sidebarWorkspacesCollapsed
		w.sidebarWorkspacesExpanded = !w.sidebarWorkspacesCollapsed
	case hitSidebarToggleAgents:
		w.sidebarAgentsManualState = true
		w.sidebarAgentsCollapsed = !w.sidebarAgentsCollapsed
	case hitSidebarToggleNeedsYou:
		w.sidebarNeedsYouExpanded = !w.sidebarNeedsYouExpanded
	case hitSidebarToggle:
		c.sidebarHidden = !c.sidebarHidden
	case hitChatToggle:
		w.toggleChatPanel()
	case hitChatSend:
		w.sendChatMessage(c)
	case hitChatStop:
		w.stopChatTurn(c)
	case hitChatClear:
		w.clearChatThread(c)
	case hitChatSync:
		w.syncChatTerminalOutput(c, true)
	case hitChatProvider:
		w.selectChatProvider(c, h.Label)
	case hitChatToolToggle:
		w.chatMenu = nil
		w.toggleChatTool(c, h.Label)
	case hitChatOption:
		w.handleChatOption(c, h.Label, h.Rect)
	case hitChatMenuItem:
		w.handleChatMenuItemClick(c, h.Label)
	case hitChatNewSession:
		w.startNewChatSession(c)
	case hitRightPanelTab:
		w.chatMenu = nil
		w.setRightPanelTab(h.Label)
		if h.Label != "agent" {
			w.chatFocused = false
		}
	case hitFileEntry:
		w.handleFileEntryClick(c, h.Label)
	case hitFileUp:
		w.handleFileUpClick(c)
	case hitPreviewBack:
		w.setRightPanelTab("files")
	case hitPreviewZoomReset:
		w.resetPreviewZoom()
	case hitContextMenuAction:
		w.handleContextMenuAction(c, h.Label)
	case hitChatTUIAction:
		w.handleChatTUIAction(c, h.Label)
	case hitChatDebugTUI:
		w.toggleAgentTerminalTab(c)
	case hitAgentTab:
		w.activateAgentTab(nativeUUID(h.Label), h.ID)
	case hitAgentTabClose:
		w.hideAgentTab(nativeUUID(h.Label), h.ID)
	case hitChatSetDefaultCWD:
		w.applyWorkspaceDefaultFromPane(c, nativeUUID(h.Label), h.ID)
	case hitManagedAgent:
		var targetWS uuid.UUID
		parts := strings.Split(h.Label, ":")
		if len(parts) == 2 {
			connID := nativeUUID(parts[0])
			targetWS = nativeUUID(parts[1])
			if view := w.connectionView(connID); view != nil {
				w.multi.ActivateConnection(connID)
				_ = view.session.DispatchAsync(map[string]any{"type": "workspace.activate", "workspace_id": targetWS})
			}
		} else {
			connID := nativeUUID(h.Label)
			if view := w.connectionView(connID); view != nil {
				w.multi.ActivateConnection(connID)
			}
		}
		if sess := w.activateManagedAgent(h.ID); sess != nil && targetWS == uuid.Nil {
			targetWS = sess.workspaceID
		}
		w.setChatVisibleForWorkspace(targetWS, true)
		w.setRightPanelTab("agent")
		w.chatMenu = nil
	}
}
func (w *EbitengineWindow) toggleMaximize() {
	if ebiten.IsWindowMaximized() || ebiten.IsWindowMinimized() {
		ebiten.RestoreWindow()
	} else {
		ebiten.MaximizeWindow()
	}
}
func (w *EbitengineWindow) terminalMouse(pane nativePane, p image.Point, action govt.MouseAction, button govt.MouseButton) bool {
	if c := w.active(); c != nil && !c.currentConfig().Features.MouseReporting {
		return false
	}
	input := pane.term.input
	if input.OnMouse == nil || ebiten.IsKeyPressed(ebiten.KeyShift) {
		return false
	}
	event := nativeMouseEvent(pane, p, action, button)
	event.Ctrl = ebiten.IsKeyPressed(ebiten.KeyControl)
	event.Alt = ebiten.IsKeyPressed(ebiten.KeyAlt)
	return input.OnMouse(event)
}

func nativeMouseEvent(pane nativePane, p image.Point, action govt.MouseAction, button govt.MouseButton) govt.MouseEvent {
	return govt.MouseEvent{Col: min(max(0, (p.X-pane.rect.Min.X)/pane.cw), max(0, pane.rect.Dx()/pane.cw-1)) + 1, Row: min(max(0, (p.Y-pane.rect.Min.Y)/pane.lh), max(0, pane.rect.Dy()/pane.lh-1)) + 1, X: max(0, p.X-pane.rect.Min.X) + 1, Y: max(0, p.Y-pane.rect.Min.Y) + 1, Action: action, Button: button}
}
func (w *EbitengineWindow) reportPointer(c *WorkspaceClient, p image.Point, action govt.MouseAction, button govt.MouseButton) {
	c.layoutMu.Lock()
	defer c.layoutMu.Unlock()
	c.connectionMu.RLock()
	remoteVisible := c.remoteFormVisible
	c.connectionMu.RUnlock()
	if w.updateVisible || c.settings.visible || c.workspaceClose != nil || w.disconnectConfirm != nil || remoteVisible || w.view(c).rename != nil {
		return
	}
	for _, pane := range w.view(c).panes {
		if p.In(pane.rect) {
			if action == govt.MouseMove && button == govt.MouseNone && pane.term != nil {
				pane.term.mu.RLock()
				tracking := pane.term.snapshot.MouseTracking
				pane.term.mu.RUnlock()
				if tracking != "any" {
					return
				}
			}
			w.terminalMouse(pane, p, action, button)
			return
		}
	}
}

// Pointer coordinates stay current for input and cursor shape, but repainting is
// only needed when entering or leaving a region with hover feedback. Check all
// regions: a small control can overlap a larger titlebar or tab hit region.
func nativeHoverChanged(regions []automationHit, previous, current image.Point) bool {
	if previous == current {
		return false
	}
	for _, h := range regions {
		if h.Kind == hitPane || h.Kind == hitTitlebar {
			continue
		}
		if previous.In(h.Rect) != current.In(h.Rect) {
			return true
		}
	}
	return false
}

func (w *EbitengineWindow) updateCursor(c *WorkspaceClient) {
	if w.cursorValid && w.mouse == w.cursorMouse && w.size == w.cursorSize && w.layoutRevision == w.cursorLayoutRevision {
		return
	}
	w.cursorValid = true
	w.cursorMouse = w.mouse
	w.cursorSize = w.size
	w.cursorLayoutRevision = w.layoutRevision
	c.layoutMu.Lock()
	defer c.layoutMu.Unlock()
	shape := ebiten.CursorShapeDefault
	for i := len(c.hitRegions) - 1; i >= 0; i-- {
		h := c.hitRegions[i]
		if !w.mouse.In(h.Rect) {
			continue
		}
		switch h.Kind {
		case hitSidebarResize, hitChatResize:
			shape = ebiten.CursorShapeEWResize
		case hitSidebarSectionResize:
			shape = ebiten.CursorShapeNSResize
		case hitDivider:
			if w.view(c).splits[h.Label].vertical {
				shape = ebiten.CursorShapeNSResize
			} else {
				shape = ebiten.CursorShapeEWResize
			}
		case hitPane, hitRemoteField, hitRenameField, hitChatField:
			shape = ebiten.CursorShapeText
		case hitSettingsControl:
			if strings.HasPrefix(h.Label, "field:") {
				shape = ebiten.CursorShapeText
			}
		case hitTitlebar:
			shape = ebiten.CursorShapeDefault
		default:
			shape = ebiten.CursorShapePointer
		}
		break
	}
	if !ebiten.IsWindowMaximized() {
		edges := windowResizeEdges(w.mouse, w.size, w.dp(windowResizeBorderDP), w.dp(windowResizeCornerDP))
		horizontal := edges&(1|2) != 0
		vertical := edges&(4|8) != 0
		switch {
		case (edges&1 != 0 && edges&4 != 0) || (edges&2 != 0 && edges&8 != 0):
			shape = ebiten.CursorShapeNWSEResize
		case (edges&2 != 0 && edges&4 != 0) || (edges&1 != 0 && edges&8 != 0):
			shape = ebiten.CursorShapeNESWResize
		case horizontal:
			shape = ebiten.CursorShapeEWResize
		case vertical:
			shape = ebiten.CursorShapeNSResize
		}
	}
	ebiten.SetCursorShape(shape)
}

func (w *EbitengineWindow) wheel(c *WorkspaceClient, p image.Point, dx, dy float64) bool {
	if w.updateVisible {
		return true
	}
	c.layoutMu.Lock()
	defer c.layoutMu.Unlock()
	v := w.view(c)
	if c.settings.visible {
		v.settingsOffset = settingsScrollClamp(v.settingsOffset+dy, v.settingsContentHeight, v.settingsViewport.Dy())
		return true
	}
	c.connectionMu.RLock()
	remoteVisible := c.remoteFormVisible
	c.connectionMu.RUnlock()
	if remoteVisible {
		c.connectionMu.Lock()
		c.remoteDiagnosticScroll = max(0, c.remoteDiagnosticScroll+remoteScrollSteps(dy))
		c.connectionMu.Unlock()
		return true
	}
	if w.contextMenu != nil {
		return true
	}
	if w.chatMenu != nil {
		if p.In(w.chatMenu.rect) {
			maxScroll := max(0, w.chatMenu.contentHeight-max(1, w.chatMenu.rect.Dy()-w.dp(8)))
			w.chatMenu.scroll = min(max(0, w.chatMenu.scroll+int(dy)), maxScroll)
		}
		return true
	}
	if p.In(v.tabRect) {
		delta := dx
		if c.currentConfig().UI.TabBarVerticalWheelScroll {
			delta += dy
		}
		v.tabScroll = max(0, v.tabScroll+int(delta))
		return true
	}
	if !c.sidebarHidden {
		if p.In(v.sidebarHostsRect) {
			maxS := max(0, v.sidebarHostsContentHeight-v.sidebarHostsRect.Dy())
			w.sidebarHostsScroll = min(max(0, w.sidebarHostsScroll+int(dy)), maxS)
			v.sidebarHostsScroll = w.sidebarHostsScroll
			return true
		}
		if p.In(v.sidebarWorkspacesRect) {
			maxS := max(0, v.sidebarWorkspacesContentHeight-v.sidebarWorkspacesRect.Dy())
			w.sidebarWorkspacesScroll = min(max(0, w.sidebarWorkspacesScroll+int(dy)), maxS)
			v.sidebarWorkspacesScroll = w.sidebarWorkspacesScroll
			v.sidebarScroll = w.sidebarWorkspacesScroll
			return true
		}
		if p.In(v.sidebarAgentsRect) {
			if c.currentConfig().UI.SidebarAgentMode == "split" && p.In(v.agentShelfRect) {
				v.agentShelfScroll = max(0, v.agentShelfScroll+int(dy))
				return true
			}
			maxS := max(0, v.sidebarAgentsContentHeight-v.sidebarAgentsRect.Dy())
			w.sidebarAgentsScroll = min(max(0, w.sidebarAgentsScroll+int(dy)), maxS)
			v.sidebarAgentsScroll = w.sidebarAgentsScroll
			return true
		}
		if c.currentConfig().UI.SidebarAgentMode == "split" && p.In(v.agentShelfRect) {
			v.agentShelfScroll = max(0, v.agentShelfScroll+int(dy))
			return true
		}
		if p.In(v.sidebarRect) {
			w.sidebarWorkspacesScroll = max(0, w.sidebarWorkspacesScroll+int(dy))
			v.sidebarWorkspacesScroll = w.sidebarWorkspacesScroll
			v.sidebarScroll = w.sidebarWorkspacesScroll
			return true
		}
	}
	if w.isChatVisible() && p.In(w.chatListRect) {
		switch w.currentRightPanelTab() {
		case "files":
			if w.rightFiles != nil {
				w.rightFiles.scroll = max(0, w.rightFiles.scroll+int(dy))
			}
		case "preview":
			if w.rightFiles != nil {
				if ebiten.IsKeyPressed(ebiten.KeyMeta) || ebiten.IsKeyPressed(ebiten.KeyControl) {
					if dy != 0 {
						w.zoomPreviewAt(p, math.Exp(-dy*0.0025))
					}
				} else {
					w.rightFiles.mu.Lock()
					w.rightFiles.previewScroll = max(0, w.rightFiles.previewScroll+int(dy))
					w.rightFiles.previewScrollX = max(0, w.rightFiles.previewScrollX+int(dx))
					w.rightFiles.mu.Unlock()
				}
			}
		default:
			w.chatScroll = max(0, w.chatScroll+int(dy))
		}
		return true
	}
	for _, pane := range v.panes {
		if p.In(pane.rect) {
			steps := terminalWheelStep(dy)
			action := govt.MouseDown
			if steps < 0 {
				action = govt.MouseUp
				steps = -steps
			}
			accepted := false
			for i := 0; i < min(steps, 64); i++ {
				if w.terminalMouse(pane, p, action, govt.MouseWheel) {
					accepted = true
				}
			}
			if accepted {
				return true
			}
			if pane.term.input.OnScroll != nil {
				lines := terminalWheelStep(dy)
				pane.term.input.OnScroll(lines)
				return true
			}
		}
	}
	return false
}

// One ordinary wheel unit is 40 logical pixels in the native input path.
// Small gestures move one line; aggregated fast gestures retain their magnitude.
// Local history jumps are bounded; application report emission is capped at 64.
func terminalWheelStep(delta float64) int {
	return terminalWheelSteps(delta, 40)
}

func terminalWheelSteps(delta, unit float64) int {
	if delta == 0 || math.IsNaN(delta) || unit <= 0 {
		return 0
	}
	steps := max(1, int(math.Min(65536, math.Abs(delta)/unit)))
	if delta < 0 {
		return -steps
	}
	return steps
}

func (w *EbitengineWindow) settingsAction(c *WorkspaceClient, label string) {
	c.layoutMu.Lock()
	defer c.layoutMu.Unlock()
	s := &c.settings
	if s.agents.rulesEditor != nil {
		if label == "agent-rules:sample" {
			c.sampleAgentRule()
		} else if strings.HasPrefix(label, "agent-rules:") {
			s.agentRuleAction(strings.TrimPrefix(label, "agent-rules:"))
		}
		return
	}
	if s.saving || s.group == settingsGroupAgents && s.agents.busy {
		return
	}
	if label == "agent:edit-rules" {
		s.openAgentRules()
		return
	}
	if strings.HasPrefix(label, "agent:") {
		action := strings.TrimPrefix(label, "agent:")
		if action == "close" {
			if !s.agents.busy {
				s.cancelChanges()
			}
			return
		}
		if strings.HasPrefix(action, "cycle:") {
			name := strings.TrimPrefix(action, "cycle:")
			for i := range s.fields {
				f := &s.fields[i]
				if f.group == "Agents" && f.name == name {
					choices := sidebarSettingChoices(*f)
					for j, ch := range choices {
						if ch.value == f.editor.Text() {
							f.editor.SetText(choices[(j+1)%len(choices)].value)
							break
						}
					}
				}
			}
			return
		}
		c.agentSettingsAction(action)
		return
	}
	if (c.ServerPanelState().WebVisible || s.group == settingsGroupWeb) && (label == "field:Web.TLSCertFile" || label == "field:Web.TLSKeyFile") {
		action := "web-select-cert"
		if label == "field:Web.TLSKeyFile" {
			action = "web-select-key"
		}
		c.webServerAction(action)
		return
	}
	switch label {
	case "open-config-folder":
		c.openConfigFolder()
	case "cancel":
		c.closeWebService()
		s.cancelChanges()
	case "scrim":
		if c.ServerPanelState().WebVisible {
			c.webServerAction("web-dismiss")
			return
		}
		if !s.visible {
			c.connectionMu.Lock()
			if !c.remoteConnecting {
				c.remoteFormVisible = false
			}
			c.connectionMu.Unlock()
			w.view(c).remoteFocused = false
		}
	case "defaults":
		if s.agentDirty() {
			s.message = "Save or discard Agent changes before resetting preferences"
			return
		}
		initial := s.initial
		c.openSettingsConfig(goconfig.Default())
		s.initial = initial
		w.view(c).settingsScroll = 0
		w.view(c).settingsOffset = 0
	case "save":
		w.saveSettings(c)
	default:
		if strings.HasPrefix(label, "choice:") {
			parts := strings.SplitN(strings.TrimPrefix(label, "choice:"), ":", 2)
			if len(parts) == 2 {
				for i := range s.fields {
					if len(sidebarSettingChoices(s.fields[i])) > 0 && s.fields[i].name == parts[0] {
						s.fields[i].editor.SetText(parts[1])
						s.focus = i
					}
				}
			}
		}
		if strings.HasPrefix(label, "language:") {
			language := strings.TrimPrefix(label, "language:")
			if language == "en" || language == "zh-Hans" {
				s.draft.UI.Language = language
				for i := range s.fields {
					if s.fields[i].group == "UI" && s.fields[i].name == "Language" {
						s.fields[i].editor.SetText(language)
						s.focus = i
					}
				}
			}
		}
		if strings.HasPrefix(label, "server:") {
			c.serverAction(strings.TrimPrefix(label, "server:"))
			return
		}
		if strings.HasPrefix(label, "category:") {
			if label != "category:Server" && label != "category:Web" {
				c.cancelWebPairing()
				if s.group == settingsGroupServer || s.group == settingsGroupWeb {
					c.server.mu.Lock()
					c.server.webConfigVisible = false
					c.server.devicesVisible = false
					c.server.capabilitiesVisible = false
					c.server.mu.Unlock()
					c.setWebConfigFields(c.currentConfig().Web)
				}
			}
			for i, name := range settingsGroups {
				if label == "category:"+name {
					s.group = i
					if i == settingsGroupWeb {
						c.refreshWebTab()
					}
					if i == settingsGroupAgents {
						c.loadAgentSettings()
					}
					s.focus = -1
					w.view(c).settingsScroll = 0
					w.view(c).settingsOffset = 0
				}
			}
		}
		if strings.HasPrefix(label, "field:") {
			for i := range s.fields {
				f := &s.fields[i]
				if label == "field:"+f.group+"."+f.name {
					s.focus = i
					if f.kind == reflect.Bool {
						f.toggle.Value = !f.toggle.Value
					}
					break
				}
			}
		}
	}
}
func (w *EbitengineWindow) saveSettings(c *WorkspaceClient) {
	s := &c.settings
	if s.agentDirty() {
		s.message = "Save Agent changes on the Agents page first"
		return
	}
	cfg, err := s.parse()
	if err != nil {
		s.message = err.Error()
		return
	}
	if c.remoteDestination != "" {
		cfg.Web = c.currentConfig().Web
	}
	if c.configPath == "" {
		s.message = "Settings path is unavailable"
		return
	}
	if c.settingsStore != nil {
		if !c.settingsStore.saving.CompareAndSwap(false, true) {
			s.message = "Another connection is saving settings"
			return
		}
		if s.base != c.settingsStore.value.Load() {
			c.settingsStore.saving.Store(false)
			s.message = "Settings changed in another connection. Cancel and reopen to reload them."
			return
		}
	}
	s.saving = true
	s.message = "Saving…"
	result := make(chan settingsSave, 1)
	s.result = result
	path := c.configPath
	go func() {
		err := goconfig.SavePreferences(path, cfg)
		if c.settingsStore != nil {
			if err == nil {
				c.settingsStore.value.Store(&cfg)
			}
			c.settingsStore.saving.Store(false)
		}
		result <- settingsSave{cfg, err}
		w.Invalidate()
		ebiten.ScheduleFrame()
	}()
}
func (w *EbitengineWindow) connectRemote(c *WorkspaceClient) {
	c.layoutMu.Lock()
	c.connectionMu.Lock()
	if c.remoteAuthReply != nil {
		value := c.remoteAuthEditor.Text()
		c.remoteAuthEditor.SetText("")
		select {
		case c.remoteAuthReply <- &value:
		default:
		}
		c.connectionMu.Unlock()
		c.layoutMu.Unlock()
		return
	}
	c.connectionMu.Unlock()
	destination := strings.TrimSpace(c.remoteEditor.Text())
	c.layoutMu.Unlock()
	connect, _ := c.connectionActions()
	if connect == nil {
		return
	}
	c.connectionMu.Lock()
	if c.remoteConnecting {
		c.connectionMu.Unlock()
		return
	}
	if destination == "" {
		c.remoteError = c.tr("Enter an SSH destination")
		c.connectionMu.Unlock()
		return
	}
	c.remoteConnecting = true
	c.remoteError = ""
	c.remoteDiagnosticScroll = 0
	c.connectionMu.Unlock()
	go func() {
		err := connect(destination)
		c.connectionMu.Lock()
		c.remoteConnecting = false
		if err != nil {
			c.remoteError = err.Error()
		} else {
			c.remoteFormVisible = false
			c.remoteClearEditor = true
		}
		c.connectionMu.Unlock()
		w.Invalidate()
		ebiten.ScheduleFrame()
	}()
}

// Native and control keys share this handler. No Gio router or rendering is
// involved: the existing VT encoder is reused only for terminal escape codes.
func (w *EbitengineWindow) key(c *WorkspaceClient, spec string) bool {
	c.layoutMu.Lock()
	defer c.layoutMu.Unlock()
	if w.updateVisible {
		if strings.EqualFold(spec, "escape") {
			w.updateAction("close")
		}
		return true
	}
	v := w.view(c)
	if c.workspaceClose != nil {
		return c.handleWorkspaceCloseKey(spec)
	}
	if w.disconnectConfirm != nil {
		return w.handleDisconnectConfirmKey(c, spec)
	}
	if w.contextMenu != nil && strings.EqualFold(spec, "escape") {
		w.contextMenu = nil
		return true
	}
	if c.serverRestart != nil {
		return c.handleServerRestartKey(spec)
	}
	if ev, ok := automationInputEvent(spec); ok {
		if pressed, isKey := ev.(key.Event); isKey {
			bindings := c.currentConfig().Shortcuts
			if shortcutMatches(pressed, bindings.IgnoreQuit) {
				return true
			}
			if shortcutMatches(pressed, bindings.HideWindow) {
				w.menuAction("hide-window")
				return true
			}
			if shortcutMatches(pressed, bindings.MinimizeWindow) {
				w.menuAction("minimize-window")
				return true
			}
			if shortcutMatches(pressed, bindings.NewWindow) {
				w.startNewWindow()
				return true
			}
			if !c.settings.visible && v.rename == nil {
				if shortcutMatches(pressed, bindings.ConnectRemote) {
					c.connectionMu.Lock()
					c.remoteFormVisible = true
					c.remoteError = ""
					c.connectionMu.Unlock()
					v.remoteFocused = true
					return true
				}
				if shortcutMatches(pressed, bindings.RenameWorkspace) {
					c.mu.RLock()
					id := c.state.ActiveWorkspace
					c.mu.RUnlock()
					if id != nil {
						w.openRename(c, "workspace", *id)
					}
					return true
				}
				if shortcutMatches(pressed, bindings.RenameTab) {
					c.mu.RLock()
					ws := activeWorkspace(c.state)
					c.mu.RUnlock()
					if ws != nil && ws.ActiveTab != nil {
						w.openRename(c, "tab", *ws.ActiveTab)
					}
					return true
				}
				if c.currentConfig().UI.WorkspaceNavigationAcrossHosts {
					if shortcutMatches(pressed, bindings.NextWorkspace) {
						return w.cycleWorkspaceAcrossHosts(1)
					}
					if shortcutMatches(pressed, bindings.PreviousWorkspace) {
						return w.cycleWorkspaceAcrossHosts(-1)
					}
				}
			}
		}
	}
	if v.rename != nil {
		if strings.EqualFold(spec, "escape") {
			v.rename = nil
			return true
		}
		if strings.EqualFold(spec, "enter") || strings.EqualFold(spec, "return") {
			w.submitRename(c)
			return true
		}
		return w.editEditor(&v.rename.editor, spec)
	}
	c.connectionMu.RLock()
	remote := c.remoteFormVisible
	c.connectionMu.RUnlock()
	if remote {
		c.connectionMu.RLock()
		auth := c.remoteAuthReply != nil
		c.connectionMu.RUnlock()
		if auth {
			if strings.EqualFold(spec, "escape") {
				c.connectionMu.Lock()
				select {
				case c.remoteAuthReply <- nil:
				default:
				}
				c.remoteAuthEditor.SetText("")
				c.connectionMu.Unlock()
				return true
			}
			if strings.EqualFold(spec, "enter") || strings.EqualFold(spec, "return") {
				go w.connectRemote(c)
				return true
			}
			return w.editEditor(&c.remoteAuthEditor, spec)
		}
		if !v.remoteFocused {
			return true
		}
		if strings.EqualFold(spec, "escape") {
			c.connectionMu.Lock()
			if !c.remoteConnecting {
				c.remoteFormVisible = false
			}
			c.connectionMu.Unlock()
			return true
		}
		if strings.EqualFold(spec, "Return") || strings.EqualFold(spec, "Enter") {
			go w.connectRemote(c)
			return true
		}
		return w.editEditor(&c.remoteEditor, spec)
	}
	if c.settings.visible && c.settings.agents.rulesEditor != nil {
		if strings.EqualFold(spec, "escape") {
			c.settings.closeAgentRules()
			return true
		}
		if c.settings.agents.rulesEditor.sampling {
			return true
		}
		if strings.EqualFold(spec, "Tab") || strings.EqualFold(spec, "shift-Tab") {
			return true
		}
		if i := c.settings.focus; i >= 0 && i < len(c.settings.fields) && c.settings.fields[i].group == "AgentRules" {
			return w.editEditor(&c.settings.fields[i].editor, spec)
		}
		return true
	}
	if !c.settings.visible {
		if ev, ok := automationInputEvent(spec); ok {
			if pressed, ok := ev.(key.Event); ok && shortcutMatches(pressed, c.currentConfig().Shortcuts.ToggleRightSidebar) {
				w.toggleChatPanel()
				return true
			}
		}
	}
	if c.dispatchShortcut(spec) {
		return true
	}
	if w.contextMenu != nil && strings.EqualFold(spec, "escape") {
		w.contextMenu = nil
		return true
	}
	if w.chatMenu != nil && strings.EqualFold(spec, "escape") {
		w.chatMenu = nil
		return true
	}
	if !c.settings.visible && w.isChatVisible() && w.chatFocused && w.chatSessionActive(c) {
		if strings.EqualFold(spec, "escape") {
			w.chatFocused = false
			return true
		}
		if strings.EqualFold(spec, "shift-enter") || strings.EqualFold(spec, "shift-return") {
			w.chatEditor.Insert("\n")
			return true
		}
		if strings.EqualFold(spec, "enter") || strings.EqualFold(spec, "return") {
			w.sendChatMessage(c)
			return true
		}
		return w.editEditor(&w.chatEditor, spec)
	}
	if c.settings.visible {
		if strings.EqualFold(spec, "escape") {
			if c.ServerPanelState().WebVisible {
				c.webServerAction("web-dismiss")
				return true
			}
			if !c.settings.saving {
				c.cancelWebPairing()
				c.settings.cancelChanges()
			}
			return true
		}
		if c.settings.saving || c.settings.group == settingsGroupAgents && c.settings.agents.busy {
			return true
		}
		webState := c.ServerPanelState()
		inWebPanel := webState.WebVisible || c.settings.group == settingsGroupWeb
		if inWebPanel && !webState.WebConfigVisible {
			return true
		}
		if strings.EqualFold(spec, "Tab") || strings.EqualFold(spec, "shift-Tab") {
			indices := []int{}
			if inWebPanel && webState.WebConfigVisible {
				for i := range c.settings.fields {
					if webSettingsFieldVisible(c.settings.fields, i) {
						indices = append(indices, i)
					}
				}
			} else {
				for _, row := range settingsRows(&c.settings) {
					if row.field >= 0 {
						indices = append(indices, row.field)
					}
				}
			}
			if len(indices) > 0 {
				at := 0
				for i, index := range indices {
					if index == c.settings.focus {
						at = i
						break
					}
				}
				delta := 1
				if strings.EqualFold(spec, "shift-Tab") {
					delta = -1
				}
				at = (at + delta + len(indices)) % len(indices)
				c.settings.focus = indices[at]
				focusRows := settingsRows(&c.settings)
				pitch := w.dp(44)
				if webState.WebVisible && webState.WebConfigVisible {
					focusRows = nil
					pitch = w.dp(40)
					for _, index := range indices {
						focusRows = append(focusRows, settingsRow{field: index})
					}
				}
				for row, item := range focusRows {
					if item.field == indices[at] {
						top := float64(row * pitch)
						bottom := top + float64(pitch)
						if top < v.settingsOffset {
							v.settingsOffset = top
						} else if bottom > v.settingsOffset+float64(v.settingsViewport.Dy()) {
							v.settingsOffset = bottom - float64(v.settingsViewport.Dy())
						}
						v.settingsOffset = settingsScrollClamp(v.settingsOffset, v.settingsContentHeight, v.settingsViewport.Dy())
						break
					}
				}
			}
			return true
		}
		if c.settings.focus < 0 || c.settings.focus >= len(c.settings.fields) {
			return false
		}
		f := &c.settings.fields[c.settings.focus]
		if f.group == "UI" && f.name == "Language" {
			if spec == "Space" || spec == "text: " || spec == "Left" || spec == "Right" {
				language := "zh-Hans"
				if f.editor.Text() == language {
					language = "en"
				}
				f.editor.SetText(language)
				c.settings.draft.UI.Language = language
				return true
			}
			return false
		}
		if f.kind == reflect.Bool {
			if spec == "Space" || spec == "text: " {
				f.toggle.Value = !f.toggle.Value
				return true
			}
			return false
		}
		return w.editEditor(&f.editor, spec)
	}
	var term *terminalClient
	if agentSess := w.activeAgentTabSession(c); agentSess != nil {
		term = agentSess.ensureTermClient(c.currentConfig())
	} else {
		id, ok := c.activeTerminalID()
		if !ok {
			return false
		}
		c.mu.RLock()
		term = c.terminals[id]
		c.mu.RUnlock()
	}
	if term == nil {
		return false
	}
	term.mu.RLock()
	snap := term.snapshot
	term.mu.RUnlock()
	bindings := c.currentConfig().Shortcuts
	ev, ok := automationInputEvent(spec)
	if !ok {
		return false
	}
	if edit, ok := ev.(key.EditEvent); ok {
		term.input.handleTerminalText(edit.Text, snap.KittyKeyboardFlags)
		return true
	}
	pressed, ok := ev.(key.Event)
	if !ok {
		return false
	}
	if kittyCtrlDisambiguated(pressed, snap.KittyKeyboardFlags) {
		if seq := EncodeKeyAdvanced(pressed, snap.ApplicationCursor, snap.KittyKeyboardFlags); len(seq) > 0 {
			term.input.emit(seq)
			return true
		}
	}
	if shortcutMatches(pressed, bindings.Paste) {
		if w.clipboardReady {
			if paths := clipboardFileURLs(); len(paths) > 0 {
				data := []byte(c.fileDropText(paths))
				if snap.BracketedPaste && c.currentConfig().Features.BracketedPaste {
					data = append(append([]byte("\x1b[200~"), data...), []byte("\x1b[201~")...)
				}
				term.input.emit(data)
				return true
			}
			// Rich clipboard sources such as Excel offer both text and images.
			// Prefer their plain text representation for normal terminal paste.
			data := clipboard.Read(clipboard.FmtText)
			// Images may also advertise their source path as plain text.
			// Keep image paste for those references and image-only contents.
			if (len(data) == 0 || clipboardImagePath(string(data))) && clipboardHasImage() {
				term.input.emit([]byte{0x16})
				return true
			}
			if snap.BracketedPaste && c.currentConfig().Features.BracketedPaste {
				data = append(append([]byte("\x1b[200~"), data...), []byte("\x1b[201~")...)
			}
			term.input.emit(data)
		}
		return true
	}
	if shortcutMatches(pressed, bindings.CopyOrInterrupt) {
		if c.currentConfig().Features.Selection && w.clipboardReady && term.input.OnCopy != nil {
			if selected := term.input.OnCopy(); selected != "" {
				clipboard.Write(clipboard.FmtText, []byte(selected))
				return true
			}
		}
		if !pressed.Modifiers.Contain(key.ModCommand) && !pressed.Modifiers.Contain(key.ModSuper) {
			term.input.emit([]byte{3})
		}
		return true
	}
	if shortcutMatches(pressed, bindings.EOF) {
		if !pressed.Modifiers.Contain(key.ModCommand) && !pressed.Modifiers.Contain(key.ModSuper) {
			term.input.emit([]byte{4})
		}
		return true
	}
	if shortcutMatches(pressed, bindings.ScrollPageUp) || shortcutMatches(pressed, bindings.ScrollPageDown) {
		lines := snap.Rows
		if shortcutMatches(pressed, bindings.ScrollPageUp) {
			lines = -lines
		}
		if term.input.OnScroll != nil {
			term.input.OnScroll(lines)
		}
		return true
	}
	if pressed.Modifiers.Contain(key.ModCommand) || pressed.Modifiers.Contain(key.ModSuper) {
		return false
	}
	if seq := EncodeKeyAdvanced(pressed, snap.ApplicationCursor, snap.KittyKeyboardFlags); len(seq) > 0 {
		term.input.emit(seq)
		return true
	}
	return false
}

func (w *EbitengineWindow) editEditor(editor *widget.Editor, spec string) bool {
	ev, ok := automationInputEvent(spec)
	if e, yes := ev.(key.Event); ok && yes && (e.Modifiers.Contain(key.ModCommand) || e.Modifiers.Contain(key.ModCtrl)) {
		start, end := editor.Selection()
		if start > end {
			start, end = end, start
		}
		value := []rune(editor.Text())
		start = min(max(0, start), len(value))
		end = min(max(0, end), len(value))
		if w.clipboardReady {
			switch e.Name {
			case "V":
				return editNativeEditor(editor, "text:"+string(clipboard.Read(clipboard.FmtText)))
			case "C", "X":
				clipboard.Write(clipboard.FmtText, []byte(string(value[start:end])))
				if e.Name == "X" {
					return editNativeEditor(editor, "text:")
				}
				return true
			}
		}
	}
	return editNativeEditor(editor, spec)
}

func editNativeEditor(editor *widget.Editor, spec string) bool {
	value := []rune(editor.Text())
	start, end := editor.Selection()
	start = min(max(0, start), len(value))
	end = min(max(0, end), len(value))
	if start > end {
		start, end = end, start
	}
	ev, ok := automationInputEvent(spec)
	if !ok {
		return false
	}
	if edit, ok := ev.(key.EditEvent); ok {
		insert := []rune(edit.Text)
		text := append(append(append([]rune{}, value[:start]...), insert...), value[end:]...)
		editor.SetText(string(text))
		at := start + len(insert)
		editor.SetCaret(at, at)
		return true
	}
	e, ok := ev.(key.Event)
	if !ok {
		return false
	}
	if e.Name == "A" && (e.Modifiers.Contain(key.ModCommand) || e.Modifiers.Contain(key.ModCtrl)) {
		editor.SetCaret(0, len(value))
		return true
	}
	if e.Name == key.NameDeleteBackward || e.Name == key.NameDeleteForward {
		if start == end {
			if e.Name == key.NameDeleteBackward && start > 0 {
				start--
			}
			if e.Name == key.NameDeleteForward && end < len(value) {
				end++
			}
		}
		editor.SetText(string(append(value[:start], value[end:]...)))
		editor.SetCaret(start, start)
		return true
	}
	caret, anchor := editor.Selection()
	pos := caret
	switch e.Name {
	case key.NameLeftArrow:
		if start != end && !e.Modifiers.Contain(key.ModShift) {
			pos = start
		} else {
			pos = max(0, caret-1)
		}
	case key.NameRightArrow:
		if start != end && !e.Modifiers.Contain(key.ModShift) {
			pos = end
		} else {
			pos = min(len(value), caret+1)
		}
	case key.NameHome:
		pos = 0
	case key.NameEnd:
		pos = len(value)
	default:
		return false
	}
	if e.Modifiers.Contain(key.ModShift) {
		editor.SetCaret(pos, anchor)
	} else {
		editor.SetCaret(pos, pos)
	}
	return true
}

func (w *EbitengineWindow) nativeKeys(c *WorkspaceClient) {
	if len(w.pressedKeys) == 0 {
		return
	}
	mods := ""
	if ebiten.IsKeyPressed(ebiten.KeyControl) {
		mods += "ctrl-"
	}
	if ebiten.IsKeyPressed(ebiten.KeyAlt) {
		mods += "alt-"
	}
	if ebiten.IsKeyPressed(ebiten.KeyShift) {
		mods += "shift-"
	}
	if ebiten.IsKeyPressed(ebiten.KeyMeta) {
		mods += "cmd-"
	}
	kittyFlags := 0
	if agentSess := w.activeAgentTabSession(c); agentSess != nil && !w.chatFocused {
		term := agentSess.ensureTermClient(c.currentConfig())
		if term != nil {
			term.mu.RLock()
			kittyFlags = term.snapshot.KittyKeyboardFlags
			term.mu.RUnlock()
		}
	} else if id, ok := c.activeTerminalID(); ok {
		c.mu.RLock()
		term := c.terminals[id]
		c.mu.RUnlock()
		if term != nil {
			term.mu.RLock()
			kittyFlags = term.snapshot.KittyKeyboardFlags
			term.mu.RUnlock()
		}
	}
	now := time.Now()
	for _, spec := range nativeKeySpecs(mods, w.composition != "", kittyFlags, func(k ebiten.Key) int {
		if w.keyRepeat.ready(k, ebiten.IsKeyPressed(k), now) {
			return 1
		}
		return 0
	}) {
		// Confirm tears the text session down. Letters never do that, so
		// repeating it on Backspace and arrows restarts the IME every tick.
		if w.composition != "" {
			w.composer.Confirm()
		}
		w.key(c, spec)
	}
}

// Enumerate physical keys from zero: KeyDigit0 is after letters, arrows and
// Backspace in Ebitengine's enum. Printable text normally comes through the IME.
// Kitty's report-all-keys flag suppresses that text path, so printable keys
// must then come from the physical event path instead.
func nativeKeySpecs(mods string, composing bool, kittyFlags int, durationOf func(ebiten.Key) int) []string {
	var specs []string
	for k := ebiten.Key(0); k <= ebiten.KeyMax; k++ {
		duration := durationOf(k)
		if duration != 1 && (duration < 22 || (duration-22)%3 != 0) {
			continue
		}
		name, printable := nativeKeyName(k, mods)
		if name == "" {
			continue
		}
		if printable && kittyFlags&kittyReportAllKeys == 0 &&
			!strings.Contains(mods, "cmd-") && !strings.Contains(mods, "ctrl-") && !strings.Contains(mods, "alt-") {
			continue
		}
		if composing && name != "Escape" {
			continue
		}
		spec := mods + name
		if printable && kittyFlags&kittyReportAllKeys != 0 && mods == "" {
			// A single printable character is normally parsed as text. Mark
			// this physical event so all-keys emits CSI-u instead of dropping it.
			spec = "key:" + spec
		}
		specs = append(specs, spec)
	}
	return specs
}

// Physical names cover terminal controls and shortcuts. Unmodified printable
// text (including non-US layouts, dead keys and keypad text) belongs to the OS
// text/IME path, so it is never also emitted from the physical key path.
func nativeKeyName(k ebiten.Key, mods string) (string, bool) {
	if k >= ebiten.KeyF1 && k <= ebiten.KeyF24 {
		return fmt.Sprintf("F%d", k-ebiten.KeyF1+1), false
	}
	named := map[ebiten.Key]string{
		ebiten.KeyEnter: "Return", ebiten.KeyNumpadEnter: "Return", ebiten.KeyTab: "Tab",
		ebiten.KeyEscape: "Escape", ebiten.KeyBackspace: "Backspace", ebiten.KeyDelete: "Delete", ebiten.KeyInsert: "Insert",
		ebiten.KeyArrowUp: "Up", ebiten.KeyArrowDown: "Down", ebiten.KeyArrowLeft: "Left", ebiten.KeyArrowRight: "Right",
		ebiten.KeyHome: "Home", ebiten.KeyEnd: "End", ebiten.KeyPageUp: "PageUp", ebiten.KeyPageDown: "PageDown",
	}
	if name := named[k]; name != "" {
		return name, false
	}
	if k >= ebiten.KeyA && k <= ebiten.KeyZ {
		return k.String(), true
	}
	if k >= ebiten.KeyNumpad0 && k <= ebiten.KeyNumpad9 {
		return fmt.Sprint(int(k - ebiten.KeyNumpad0)), true
	}
	shifted := strings.Contains(mods, "shift-") && !strings.Contains(mods, "cmd-")
	if k >= ebiten.KeyDigit0 && k <= ebiten.KeyDigit9 {
		if shifted {
			return string(")!@#$%^&*("[k-ebiten.KeyDigit0]), true
		}
		return fmt.Sprint(int(k - ebiten.KeyDigit0)), true
	}
	punctuation := map[ebiten.Key][2]string{
		ebiten.KeySpace: {"Space", "Space"}, ebiten.KeyBackquote: {"`", "~"},
		ebiten.KeyMinus: {"minus", "_"}, ebiten.KeyEqual: {"=", "+"},
		ebiten.KeyBracketLeft: {"[", "{"}, ebiten.KeyBracketRight: {"]", "}"},
		ebiten.KeyBackslash: {"\\", "|"}, ebiten.KeyIntlBackslash: {"\\", "|"},
		ebiten.KeySemicolon: {";", ":"}, ebiten.KeyQuote: {"'", "\""},
		ebiten.KeyComma: {",", "<"}, ebiten.KeyPeriod: {".", ">"}, ebiten.KeySlash: {"/", "?"},
		ebiten.KeyNumpadAdd: {"+", "+"}, ebiten.KeyNumpadSubtract: {"minus", "minus"},
		ebiten.KeyNumpadMultiply: {"*", "*"}, ebiten.KeyNumpadDivide: {"/", "/"},
		ebiten.KeyNumpadDecimal: {".", "."}, ebiten.KeyNumpadEqual: {"=", "="},
	}
	if names, ok := punctuation[k]; ok {
		if shifted {
			return names[1], true
		}
		return names[0], true
	}
	// Modifier/lock keys update OS state. PrintScreen/Pause/media keys are OS
	// actions and have no bytes in the legacy VT keyboard protocol.
	return "", false
}

func (w *EbitengineWindow) initComposer() {
	w.composer.OnNewSession = func() *textinput.SessionOptions {
		c := w.active()
		if c == nil || !w.isFocused() || w.updateVisible {
			return nil
		}
		c.layoutMu.Lock()
		defer c.layoutMu.Unlock()
		r := image.Rect(w.dp(20), w.dp(100), w.dp(22), w.dp(120))
		var editor *widget.Editor
		if rename := w.view(c).rename; rename != nil {
			editor = &rename.editor
			for _, hit := range c.hitRegions {
				if hit.Kind == hitRenameField {
					r = hit.Rect
					break
				}
			}
		} else if c.settings.visible && c.settings.focus >= 0 && c.settings.focus < len(c.settings.fields) {
			f := &c.settings.fields[c.settings.focus]
			if f.kind != reflect.Bool {
				editor = &f.editor
				for _, hit := range c.hitRegions {
					if hit.Label == "field:"+f.group+"."+f.name {
						r = hit.Rect
						break
					}
				}
			}
		} else if w.view(c).remoteFocused {
			if c.remoteAuthReply != nil {
				editor = &c.remoteAuthEditor
			} else {
				editor = &c.remoteEditor
			}
			for _, hit := range c.hitRegions {
				if hit.Kind == hitRemoteField {
					r = hit.Rect
					break
				}
			}
		} else if w.isChatVisible() && w.chatFocused {
			editor = &w.chatEditor
			if !w.chatInputRect.Empty() {
				r = w.chatInputRect
			}
		}
		if editor != nil {
			value := []rune(editor.Text())
			caret, _ := editor.Selection()
			caret = min(max(0, caret), len(value))
			face := w.fonts.face(c.currentConfig().UI.UIFontFamily, float64(w.dp(float64(c.currentConfig().UI.UIFontSize))), false, false, false)
			width, _ := text.Measure(string(value[:caret]), face, 0)
			if w.fieldEditor == editor {
				width -= w.fieldScroll
			}
			x := min(r.Max.X-w.dp(10), r.Min.X+w.dp(10)+int(width))
			return w.caretSessionOptions(image.Rect(x, r.Min.Y+w.dp(6), x+1, r.Max.Y-w.dp(6)))
		}
			paneID := c.frameFocusedPane
			if agentSess := w.activeAgentTabSession(c); agentSess != nil {
				paneID = agentSess.id
			}
			if pane, ok := w.view(c).panes[paneID]; ok {
				pane.term.mu.RLock()
				snap := pane.term.snapshot
				pane.term.mu.RUnlock()
				if snap.CursorY < 0 || snap.CursorY >= snap.Rows || snap.CursorX < 0 || snap.CursorX >= snap.Cols {
					return nil
				}
				x, y := pane.rect.Min.X+snap.CursorX*pane.cw, pane.rect.Min.Y+snap.CursorY*pane.lh
				r = image.Rect(x, y, x+pane.cw, y+pane.lh)
			}
			return w.caretSessionOptions(r)
		}
		w.composer.OnComposition = func(comp *textinput.Composition) {
			w.composition = comp.Text()
			imeComposing.Store(w.composition != "")
			if c := w.active(); c != nil {
				c.layoutMu.Lock()
				id := c.frameActiveTerminal
				accepts := w.terminalAcceptsIME(c)
				c.layoutMu.Unlock()
				if !accepts {
					w.clearTerminalIME(c, id)
					return
				}
				var term *terminalClient
				if agentSess := w.activeAgentTabSession(c); agentSess != nil {
					term = agentSess.ensureTermClient(c.currentConfig())
				} else {
					c.mu.RLock()
					term = c.terminals[id]
					c.mu.RUnlock()
				}
				if term != nil {
					term.mu.Lock()
					term.imePreedit = w.composition
					term.imeComposing = w.composition != ""
					term.mu.Unlock()
				}
			}
		}
	w.composer.OnCommit = func(commit *textinput.Commit) {
		w.imeCommitted = true
		if c := w.active(); c != nil && commit.Text() != "" {
			w.key(c, "text:"+commit.Text())
		}
	}
}

func (w *EbitengineWindow) terminalAcceptsIME(c *WorkspaceClient) bool {
	if c == nil || w.updateVisible || c.settings.visible || c.workspaceClose != nil || w.disconnectConfirm != nil {
		return false
	}
	v := w.view(c)
	if v.remoteFocused || v.rename != nil {
		return false
	}
	c.connectionMu.RLock()
	remoteVisible := c.remoteFormVisible
	c.connectionMu.RUnlock()
	if remoteVisible {
		return false
	}
	if w.isChatVisible() && w.chatFocused {
		return false
	}
	return true
}

func (w *EbitengineWindow) clearTerminalIME(c *WorkspaceClient, id uuid.UUID) {
	if c == nil {
		return
	}
	var term *terminalClient
	if agentSess := w.activeAgentTabSession(c); agentSess != nil {
		term = agentSess.ensureTermClient(c.currentConfig())
	} else if id != uuid.Nil {
		c.mu.RLock()
		term = c.terminals[id]
		c.mu.RUnlock()
	}
	if term != nil {
		term.mu.Lock()
		term.imePreedit = ""
		term.imeComposing = false
		term.mu.Unlock()
	}
}

func (w *EbitengineWindow) caretSessionOptions(bounds image.Rectangle) *textinput.SessionOptions {
	// Ebitengine converts logical framebuffer coordinates to platform units.
	// On macOS its GLFW coordinates are already AppKit points; dividing here
	// by the backing scale would apply that conversion a second time.
	w.inputCaret = bounds
	return &textinput.SessionOptions{CaretBounds: bounds}
}

func (w *EbitengineWindow) updateComposer(c *WorkspaceClient) (bool, error) {
	if w.updateVisible {
		w.composer.Cancel()
		return false, nil
	}
		c.layoutMu.Lock()
		target := inputTargetID{client: c, kind: 0, id: c.frameActiveTerminal}
		if w.view(c).rename != nil {
			target = inputTargetID{client: c, kind: 1, id: w.view(c).rename.id}
		} else if c.settings.visible {
			target = inputTargetID{client: c, kind: 2, focus: c.settings.focus}
		} else if w.view(c).remoteFocused {
			target = inputTargetID{client: c, kind: 3}
		} else if w.isChatVisible() && w.chatFocused {
			target = inputTargetID{client: c, kind: 4}
		} else if agentSess := w.activeAgentTabSession(c); agentSess != nil {
			target = inputTargetID{client: c, kind: 0, id: agentSess.id}
		}
		c.layoutMu.Unlock()
	focused := w.isFocused()
	if !w.inputTargetSet || target != w.inputTargetKey || !focused {
		w.composer.Cancel()
		w.inputTargetKey = target
		w.inputTargetSet = true
	}
	if !focused {
		return false, nil
	}
	// The platform text session is edge-triggered. Cancelling it because the
	// caret moved clears every keystroke queued since the previous frame.
	// Keep the session and only slide its caret rectangle.
	if w.composition == "" {
		if opts := w.composer.OnNewSession(); opts != nil {
			repositionTextInput(opts.CaretBounds, w.scale, &w.imeFrame)
		}
	}
	handled, err := w.composer.Update()
	if err != nil {
		return false, err
	}
	if !handled {
		w.inputChars = ebiten.AppendInputChars(w.inputChars[:0])
		if len(w.inputChars) > 0 && !ebiten.IsKeyPressed(ebiten.KeyMeta) && !ebiten.IsKeyPressed(ebiten.KeyControl) {
			w.key(c, "text:"+string(w.inputChars))
			handled = true
		}
	}
	return handled, nil
}

func remoteScrollSteps(delta float64) int {
	steps := int(delta / 16)
	if steps == 0 && delta != 0 {
		if delta > 0 {
			return 1
		}
		return -1
	}
	return steps
}
