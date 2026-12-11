package goui

import (
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
	"github.com/hajimehoshi/ebiten/v2/vector"
)

const (
	defaultChatPanelWidth float32 = 340
	minChatPanelWidth     float32 = 240
	maxChatPanelWidth     float32 = 540
)

type chatMessage struct {
	role      string // "user", "assistant", or "tool"
	sender    string
	text      string
	timestamp time.Time
	tools     []chatToolCall
	expanded  bool
}

type chatDropdownItem struct {
	label    string
	sub      string
	value    string
	selected bool
	disabled bool
	session  *protocolSessionItem
}

type chatDropdownMenu struct {
	kind          string // "provider", "resume", "model", "thinking", "permission", "sandbox"
	anchor        image.Rectangle
	rect          image.Rectangle
	upward        bool
	scroll        int
	contentHeight int
	items         []chatDropdownItem
}

type chatContext struct {
	sessionKey    uuid.UUID
	focusedPane   uuid.UUID
	hasDefaultCWD bool
	defaultCWD    string
	cwd           string
	cwdName       string
	isRemote      bool
	hostTag       string
}

func (w *EbitengineWindow) ensureChatInit() {
	w.chatMu.Lock()
	defer w.chatMu.Unlock()
	if !w.chatInitialized {
		w.chatInitialized = true
		if w.chatWidth <= 0 {
			w.chatWidth = defaultChatPanelWidth
		}
		if w.rightPanelTab == "" {
			w.rightPanelTab = "agent"
		}
	}
}

func (w *EbitengineWindow) activeWorkspaceID() uuid.UUID {
	if w.multi == nil {
		return uuid.Nil
	}
	c := w.active()
	if c == nil {
		return uuid.Nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.state.ActiveWorkspace == nil {
		return uuid.Nil
	}
	return *c.state.ActiveWorkspace
}

func (w *EbitengineWindow) setChatVisibleForWorkspace(wsID uuid.UUID, visible bool) {
	w.ensureChatInit()
	w.chatMu.Lock()
	if wsID != uuid.Nil {
		if w.workspaceChatVisible == nil {
			w.workspaceChatVisible = make(map[uuid.UUID]bool)
		}
		w.workspaceChatVisible[wsID] = visible
	}
	w.chatVisible = visible
	w.chatMu.Unlock()
	if !visible {
		w.chatFocused = false
		w.chatMenu = nil
	}
}

func (w *EbitengineWindow) currentRightPanelTab() string {
	w.ensureChatInit()
	w.chatMu.Lock()
	defer w.chatMu.Unlock()
	if w.rightPanelTab == "" {
		w.rightPanelTab = "agent"
	}
	return w.rightPanelTab
}

func (w *EbitengineWindow) setRightPanelTab(tab string) {
	if tab == "" {
		tab = "agent"
	}
	w.ensureChatInit()
	w.chatMu.Lock()
	w.rightPanelTab = tab
	w.chatMu.Unlock()
}

func (w *EbitengineWindow) isChatVisible() bool {
	w.ensureChatInit()
	wsID := w.activeWorkspaceID()
	w.chatMu.Lock()
	defer w.chatMu.Unlock()
	if wsID != uuid.Nil {
		return w.workspaceChatVisible[wsID]
	}
	return w.chatVisible
}

func (w *EbitengineWindow) chatPanelHasFocus() bool {
	return w.isChatVisible() && w.currentRightPanelTab() == "agent" && w.chatFocused
}

func (w *EbitengineWindow) chatSessionActive(c *WorkspaceClient) bool {
	ctx := w.chatContextFor(c)
	if ctx.sessionKey == uuid.Nil {
		return false
	}
	w.chatMu.Lock()
	sess := w.activeChatSessionLocked(ctx.sessionKey)
	w.chatMu.Unlock()
	return sess != nil && sess.isActive()
}

func (w *EbitengineWindow) currentChatWidth() float32 {
	w.ensureChatInit()
	if w.chatWidth <= 0 {
		return defaultChatPanelWidth
	}
	return w.chatWidth
}

func (w *EbitengineWindow) currentChatProvider() string {
	w.ensureChatInit()
	if w.chatProvider == "" {
		w.chatProvider = detectAvailableProvider("pi")
	}
	return w.chatProvider
}

func (w *EbitengineWindow) currentChatProviderFor(c *WorkspaceClient) string {
	w.ensureChatInit()
	preferred := "pi"
	if c != nil {
		if cfgPref := strings.TrimSpace(c.currentConfig().UI.ChatDefaultAgent); cfgPref != "" {
			preferred = cfgPref
		}
	}
	avail := c.ProviderAvailabilityMap()
	if w.chatProvider == "" || (len(avail) > 0 && !c.ProviderAvailable(w.chatProvider)) {
		w.chatProvider = detectAvailableProviderWithAvailability(preferred, avail)
	}
	return w.chatProvider
}

func (w *EbitengineWindow) toggleChatPanel() {
	w.ensureChatInit()
	wsID := w.activeWorkspaceID()
	w.setChatVisibleForWorkspace(wsID, !w.isChatVisible())
}

func (w *EbitengineWindow) chatContextFor(c *WorkspaceClient) chatContext {
	var ctx chatContext
	if c == nil {
		return ctx
	}
	c.mu.RLock()
	state := c.state
	c.mu.RUnlock()

	if state.ActiveWorkspace != nil {
		ctx.sessionKey = *state.ActiveWorkspace
		if defDir := c.WorkspaceDefaultCWD(*state.ActiveWorkspace); defDir != "" {
			ctx.hasDefaultCWD = true
			ctx.defaultCWD = defDir
			ctx.cwd = defDir
		}
	} else if state.FocusedPane != nil {
		ctx.sessionKey = *state.FocusedPane
	}

	var focusedPane uuid.UUID
	if state.FocusedPane != nil {
		focusedPane = *state.FocusedPane
		ctx.focusedPane = focusedPane
	}
	if ctx.cwd == "" && focusedPane != uuid.Nil {
		ctx.cwd = w.resolvePaneCWD(c, focusedPane)
	}
	if ctx.cwd == "" {
		for _, raw := range state.Agents {
			a, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if nativeUUID(a["pane_id"]) == focusedPane {
				if dir, ok := a["cwd"].(string); ok && dir != "" {
					ctx.cwd = dir
					break
				}
			}
		}
	}
	if ctx.cwd == "" {
		if ws := activeWorkspace(state); ws != nil {
			if tab := activeTab(*ws); tab != nil {
				ctx.cwd = findPaneCWDInPaneTree(c.cachedTabTree(state, *tab), focusedPane)
			}
		}
	}
	if ctx.cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			ctx.cwd = wd
		}
	}
	if ctx.cwd != "" {
		ctx.cwdName = filepath.Base(filepath.Clean(ctx.cwd))
	}
	if w.multi != nil {
		activeID := w.multi.ActiveConnectionID()
		for _, host := range w.hosts() {
			if host.entry.ID == activeID && host.entry.Kind == "remote" {
				ctx.isRemote = true
				ctx.hostTag = host.entry.Name
				break
			}
		}
	}
	return ctx
}

func findPaneCWDInPaneTree(node *paneTree, paneID uuid.UUID) string {
	if node == nil {
		return ""
	}
	if node.Type == "leaf" {
		if paneID != uuid.Nil && node.PaneID != paneID {
			return ""
		}
		if node.Terminal != nil && node.Terminal.Summary.CWD != "" {
			return node.Terminal.Summary.CWD
		}
		return ""
	}
	if first := findPaneCWDInPaneTree(node.First, paneID); first != "" {
		return first
	}
	return findPaneCWDInPaneTree(node.Second, paneID)
}

func (w *EbitengineWindow) activeChatSessionLocked(wsID uuid.UUID) *protocolSession {
	if wsID == uuid.Nil || w.chatSessions == nil {
		return nil
	}
	if w.workspaceActiveAgent != nil {
		if agentID := w.workspaceActiveAgent[wsID]; agentID != uuid.Nil {
			if sess := w.chatSessions[agentID]; sess != nil {
				return sess
			}
		}
	}
	return nil
}

func (w *EbitengineWindow) createChatSessionLocked(wsID uuid.UUID, provider, cwd string) *protocolSession {
	if wsID == uuid.Nil {
		return nil
	}
	if w.chatSessions == nil {
		w.chatSessions = make(map[uuid.UUID]*protocolSession)
	}
	if w.workspaceActiveAgent == nil {
		w.workspaceActiveAgent = make(map[uuid.UUID]uuid.UUID)
	}
	sess := newProtocolSession(provider, cwd, func() {
		w.invalidateOutput()
	})
	sess.workspaceID = wsID
	sess.onExit = func(exitCode int, userRequested bool) {
		w.closeManagedAgent(sess.id)
	}
	w.chatSessions[sess.id] = sess
	w.chatSessionOrder = append(w.chatSessionOrder, sess.id)
	w.workspaceActiveAgent[wsID] = sess.id
	return sess
}

func (w *EbitengineWindow) closeManagedAgent(agentID uuid.UUID) {
	if agentID == uuid.Nil {
		return
	}
	w.chatMu.Lock()
	sess := w.chatSessions[agentID]
	if sess == nil {
		w.chatMu.Unlock()
		return
	}
	wsID := sess.workspaceID
	delete(w.chatSessions, agentID)
	filtered := w.chatSessionOrder[:0]
	for _, id := range w.chatSessionOrder {
		if id != agentID {
			filtered = append(filtered, id)
		}
	}
	w.chatSessionOrder = filtered
	if w.workspaceActiveAgentTab != nil && w.workspaceActiveAgentTab[wsID] == agentID {
		delete(w.workspaceActiveAgentTab, wsID)
	}
	if w.workspaceActiveAgent != nil && w.workspaceActiveAgent[wsID] == agentID {
		var fallback uuid.UUID
		for i := len(w.chatSessionOrder) - 1; i >= 0; i-- {
			id := w.chatSessionOrder[i]
			if rem := w.chatSessions[id]; rem != nil && rem.workspaceID == wsID {
				fallback = id
				break
			}
		}
		if fallback != uuid.Nil {
			w.workspaceActiveAgent[wsID] = fallback
		} else {
			delete(w.workspaceActiveAgent, wsID)
			w.chatFocused = false
		}
	}
	w.chatMu.Unlock()

	sess.setTabVisible(false)
	sess.close()
	w.chatMenu = nil
	w.invalidateOutput()
}

func (w *EbitengineWindow) findResumedSessionLocked(wsID uuid.UUID, provider, sessionID string) *protocolSession {
	if wsID == uuid.Nil || sessionID == "" {
		return nil
	}
	for _, id := range w.chatSessionOrder {
		sess := w.chatSessions[id]
		if sess == nil || sess.workspaceID != wsID || sess.provider != provider {
			continue
		}
		sess.mu.Lock()
		match := sess.sessionID == sessionID
		sess.mu.Unlock()
		if match {
			if w.workspaceActiveAgent == nil {
				w.workspaceActiveAgent = make(map[uuid.UUID]uuid.UUID)
			}
			w.workspaceActiveAgent[wsID] = sess.id
			return sess
		}
	}
	return nil
}

func (w *EbitengineWindow) activateManagedAgent(agentID uuid.UUID) *protocolSession {
	w.chatMu.Lock()
	sess := w.chatSessions[agentID]
	if sess != nil && sess.workspaceID != uuid.Nil {
		if w.workspaceActiveAgent == nil {
			w.workspaceActiveAgent = make(map[uuid.UUID]uuid.UUID)
		}
		w.workspaceActiveAgent[sess.workspaceID] = sess.id
		w.chatProvider = sess.provider
	}
	w.chatMu.Unlock()
	w.chatMenu = nil
	w.chatScroll = 1 << 29
	return sess
}

func (w *EbitengineWindow) toggleAgentTerminalTab(c *WorkspaceClient) {
	if c == nil {
		return
	}
	ctx := w.chatContextFor(c)
	if ctx.sessionKey == uuid.Nil {
		return
	}
	w.chatMu.Lock()
	sess := w.activeChatSessionLocked(ctx.sessionKey)
	if sess == nil || !sess.isActive() {
		w.chatMu.Unlock()
		return
	}
	if w.workspaceActiveAgentTab == nil {
		w.workspaceActiveAgentTab = make(map[uuid.UUID]uuid.UUID)
	}
	wasVisible := sess.isTabVisible()
	if wasVisible {
		if w.workspaceActiveAgentTab[ctx.sessionKey] == sess.id {
			delete(w.workspaceActiveAgentTab, ctx.sessionKey)
		}
		w.chatMu.Unlock()
		sess.setTabVisible(false)
		w.chatMenu = nil
		w.invalidateOutput()
		return
	}
	w.workspaceActiveAgentTab[ctx.sessionKey] = sess.id
	w.chatMu.Unlock()

	sess.ensureTermClient(c.currentConfig())
	sess.setTabVisible(true)
	go sess.ensureTUIRunning()
	w.chatFocused = false
	w.chatMenu = nil
	w.invalidateOutput()
}

func (w *EbitengineWindow) hideAgentTab(wsID, agentID uuid.UUID) {
	w.chatMu.Lock()
	sess := w.chatSessions[agentID]
	if w.workspaceActiveAgentTab != nil && w.workspaceActiveAgentTab[wsID] == agentID {
		delete(w.workspaceActiveAgentTab, wsID)
	}
	w.chatMu.Unlock()
	if sess != nil {
		sess.setTabVisible(false)
	}
	w.invalidateOutput()
}

func (w *EbitengineWindow) activateAgentTab(wsID, agentID uuid.UUID) {
	w.chatMu.Lock()
	sess := w.chatSessions[agentID]
	if sess != nil && sess.isTabVisible() {
		if w.workspaceActiveAgentTab == nil {
			w.workspaceActiveAgentTab = make(map[uuid.UUID]uuid.UUID)
		}
		w.workspaceActiveAgentTab[wsID] = agentID
		if w.workspaceActiveAgent == nil {
			w.workspaceActiveAgent = make(map[uuid.UUID]uuid.UUID)
		}
		w.workspaceActiveAgent[wsID] = agentID
		w.chatProvider = sess.provider
	}
	w.chatMu.Unlock()
	w.chatFocused = false
	w.chatMenu = nil
	w.invalidateOutput()
}

func (w *EbitengineWindow) clearActiveAgentTab(wsID uuid.UUID) {
	if wsID == uuid.Nil {
		return
	}
	w.chatMu.Lock()
	if w.workspaceActiveAgentTab != nil {
		delete(w.workspaceActiveAgentTab, wsID)
	}
	w.chatMu.Unlock()
}

func (w *EbitengineWindow) visibleAgentTabs(wsID uuid.UUID) []*protocolSession {
	if wsID == uuid.Nil {
		return nil
	}
	w.chatMu.Lock()
	defer w.chatMu.Unlock()
	var out []*protocolSession
	for _, id := range w.chatSessionOrder {
		sess := w.chatSessions[id]
		if sess != nil && sess.workspaceID == wsID && sess.isTabVisible() {
			out = append(out, sess)
		}
	}
	return out
}

func (w *EbitengineWindow) activeAgentTabSession(c *WorkspaceClient) *protocolSession {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	var wsID uuid.UUID
	if c.state.ActiveWorkspace != nil {
		wsID = *c.state.ActiveWorkspace
	}
	c.mu.RUnlock()
	if wsID == uuid.Nil {
		return nil
	}
	w.chatMu.Lock()
	defer w.chatMu.Unlock()
	if w.workspaceActiveAgentTab == nil {
		return nil
	}
	agentID := w.workspaceActiveAgentTab[wsID]
	if agentID == uuid.Nil {
		return nil
	}
	sess := w.chatSessions[agentID]
	if sess == nil || !sess.isTabVisible() {
		return nil
	}
	return sess
}

func (w *EbitengineWindow) selectChatProvider(c *WorkspaceClient, provider string) {
	if provider == "" {
		return
	}
	if c != nil && !c.ProviderAvailable(provider) {
		return
	}
	ctx := w.chatContextFor(c)
	w.chatMu.Lock()
	w.chatProvider = provider
	if ctx.sessionKey != uuid.Nil {
		if w.workspaceActiveAgent == nil {
			w.workspaceActiveAgent = make(map[uuid.UUID]uuid.UUID)
		}
		// Keep all existing managed Agent sessions persisted in the left sidebar;
		// switch the right panel to the latest session of the chosen provider in this
		// workspace if one exists, otherwise show the start screen for that provider.
		var matched uuid.UUID
		for i := len(w.chatSessionOrder) - 1; i >= 0; i-- {
			id := w.chatSessionOrder[i]
			if sess := w.chatSessions[id]; sess != nil && sess.workspaceID == ctx.sessionKey && sess.provider == provider {
				matched = id
				break
			}
		}
		w.workspaceActiveAgent[ctx.sessionKey] = matched
	}
	w.chatMu.Unlock()
	w.chatMenu = nil
	w.chatScroll = 0
}

func (w *EbitengineWindow) startNewChatSession(c *WorkspaceClient) {
	if c == nil {
		return
	}
	w.chatMenu = nil
	ctx := w.chatContextFor(c)
	if ctx.sessionKey == uuid.Nil || !ctx.hasDefaultCWD {
		return
	}
	provider := w.currentChatProviderFor(c)
	w.chatMu.Lock()
	sess := w.createChatSessionLocked(ctx.sessionKey, provider, ctx.defaultCWD)
	w.chatMu.Unlock()
	if sess != nil {
		sess.setCWD(ctx.defaultCWD)
		sess.startNewSession()
		w.chatFocused = true
	}
	w.chatScroll = 0
}

func (w *EbitengineWindow) handleChatOption(c *WorkspaceClient, optKey string, anchor image.Rectangle) {
	if c == nil || optKey == "" {
		return
	}
	// Clicking the same menu trigger again closes it.
	if w.chatMenu != nil && w.chatMenu.kind == optKey {
		w.chatMenu = nil
		return
	}
	ctx := w.chatContextFor(c)
	if optKey == "resume" && !ctx.hasDefaultCWD {
		w.chatMenu = nil
		return
	}
	provider := w.currentChatProviderFor(c)

	w.chatMu.Lock()
	sess := w.activeChatSessionLocked(ctx.sessionKey)
	w.chatMu.Unlock()

	snap := protocolSnapshot{opts: defaultOptionsForProvider(provider)}
	if sess != nil {
		provider = sess.provider
		snap = sess.snapshot()
	}

	// Single-click action without a dropdown: Pi's live compact RPC.
	if optKey == "compact" {
		w.chatMenu = nil
		if sess != nil {
			sess.setOptionValue("compact", "")
		}
		return
	}

	var items []chatDropdownItem
	upward := true

	switch optKey {
	case "provider":
		upward = false
		c.EnsureProviderAvailability(w.invalidateOutput)
		for _, p := range chatProtocolProviders {
			avail := c.ProviderAvailable(p)
			sub := ""
			if !avail {
				sub = c.tr("Not installed")
			}
			items = append(items, chatDropdownItem{
				label:    chatProviderDisplayName(p),
				sub:      sub,
				value:    p,
				selected: avail && p == provider,
				disabled: !avail,
			})
		}
	case "resume":
		upward = false
		sessions := listCWDProtocolSessions(provider, ctx.cwd, "")
		if len(sessions) == 0 {
			items = append(items, chatDropdownItem{
				label:    c.tr("No saved sessions in this directory"),
				disabled: true,
			})
		} else {
			for i := range sessions {
				it := sessions[i]
				sub := it.modTime.Format("01-02 15:04")
				if time.Since(it.modTime) < 24*time.Hour {
					sub = it.modTime.Format("15:04")
				}
				items = append(items, chatDropdownItem{
					label:    it.title,
					sub:      sub,
					value:    it.path,
					selected: (snap.sessionPath != "" && snap.sessionPath == it.path) || (snap.sessionID != "" && snap.sessionID == it.id),
					session:  &it,
				})
			}
		}
	case "model":
		switch provider {
		case "pi":
			for _, m := range piModels {
				lbl := m
				if lbl == "" {
					lbl = c.tr("Default")
				}
				items = append(items, chatDropdownItem{label: lbl, value: m, selected: snap.opts.model == m})
			}
		case "claude":
			for _, m := range claudeModels {
				lbl := m
				if lbl == "" {
					lbl = c.tr("Default")
				}
				items = append(items, chatDropdownItem{label: lbl, value: m, selected: snap.opts.model == m})
			}
		case "codex":
			for _, m := range codexModels {
				lbl := m
				if lbl == "" {
					lbl = c.tr("Default")
				}
				items = append(items, chatDropdownItem{label: lbl, value: m, selected: snap.opts.model == m})
			}
		}
	case "thinking":
		switch provider {
		case "pi":
			for _, lvl := range piThinkingLevels {
				items = append(items, chatDropdownItem{label: lvl, value: lvl, selected: snap.thinking == lvl})
			}
		case "claude":
			for _, lvl := range claudeEfforts {
				lbl := lvl
				if lbl == "" {
					lbl = c.tr("Default")
				}
				items = append(items, chatDropdownItem{label: lbl, value: lvl, selected: snap.opts.thinking == lvl})
			}
		case "codex":
			for _, lvl := range codexReasoning {
				lbl := lvl
				if lbl == "" {
					lbl = c.tr("Default")
				}
				items = append(items, chatDropdownItem{label: lbl, value: lvl, selected: snap.opts.thinking == lvl})
			}
		}
	case "permission":
		for _, mode := range claudePermissionModes {
			items = append(items, chatDropdownItem{label: mode, value: mode, selected: snap.opts.permissionMode == mode})
		}
	case "sandbox":
		for _, sb := range codexSandboxes {
			items = append(items, chatDropdownItem{label: sb, value: sb, selected: snap.opts.sandbox == sb})
		}
	}

	if len(items) > 0 {
		w.chatMenu = &chatDropdownMenu{
			kind:   optKey,
			anchor: anchor,
			upward: upward,
			items:  items,
		}
	}
}

func (w *EbitengineWindow) handleChatMenuItemClick(c *WorkspaceClient, idxStr string) {
	menu := w.chatMenu
	w.chatMenu = nil
	if menu == nil || c == nil {
		return
	}
	idx, err := strconv.Atoi(idxStr)
	if err != nil || idx < 0 || idx >= len(menu.items) {
		return
	}
	item := menu.items[idx]
	if item.disabled {
		return
	}
	if menu.kind == "provider" {
		w.selectChatProvider(c, item.value)
		return
	}
	ctx := w.chatContextFor(c)
	if ctx.sessionKey == uuid.Nil {
		return
	}
	if menu.kind == "resume" && item.session != nil {
		if !ctx.hasDefaultCWD {
			return
		}
		provider := w.currentChatProviderFor(c)
		w.chatMu.Lock()
		sess := w.findResumedSessionLocked(ctx.sessionKey, provider, item.session.id)
		alreadyActive := sess != nil
		if sess == nil {
			sess = w.createChatSessionLocked(ctx.sessionKey, provider, ctx.defaultCWD)
		}
		w.chatMu.Unlock()
		if sess != nil {
			if !alreadyActive {
				sess.setCWD(ctx.defaultCWD)
				go sess.resumeSession(*item.session)
			}
			w.chatFocused = true
			w.chatScroll = 1 << 29
		}
		return
	}
	w.chatMu.Lock()
	sess := w.activeChatSessionLocked(ctx.sessionKey)
	w.chatMu.Unlock()
	if sess == nil {
		return
	}
	sess.setOptionValue(menu.kind, item.value)
}

func (w *EbitengineWindow) handleChatTUIAction(c *WorkspaceClient, keySeq string) {
	if c == nil || keySeq == "" {
		return
	}
	ctx := w.chatContextFor(c)
	if ctx.sessionKey == uuid.Nil {
		return
	}
	w.chatMu.Lock()
	sess := w.activeChatSessionLocked(ctx.sessionKey)
	w.chatMu.Unlock()
	if sess != nil {
		sess.respondToWaitingPrompt(keySeq)
	}
}

func (w *EbitengineWindow) toggleChatTool(c *WorkspaceClient, idxStr string) {
	if c == nil {
		return
	}
	idx, err := strconv.Atoi(idxStr)
	if err != nil {
		return
	}
	ctx := w.chatContextFor(c)
	if ctx.sessionKey == uuid.Nil {
		return
	}
	w.chatMu.Lock()
	sess := w.activeChatSessionLocked(ctx.sessionKey)
	w.chatMu.Unlock()
	if sess != nil {
		sess.toggleToolExpanded(idx)
	}
}

func (w *EbitengineWindow) sendChatMessage(c *WorkspaceClient) {
	if c == nil {
		return
	}
	textVal := strings.TrimSpace(w.chatEditor.Text())
	if textVal == "" {
		return
	}
	ctx := w.chatContextFor(c)
	if ctx.sessionKey == uuid.Nil {
		return
	}
	w.chatMu.Lock()
	sess := w.activeChatSessionLocked(ctx.sessionKey)
	w.chatMu.Unlock()
	if sess == nil || !sess.isActive() {
		return
	}
	w.chatEditor.SetText("")
	w.chatMenu = nil

	if isAgentExitCommand(textVal) {
		sess.mu.Lock()
		hasPTY := sess.ptySess != nil
		sess.mu.Unlock()
		if hasPTY {
			go sess.requestExit()
		} else {
			w.closeManagedAgent(sess.id)
		}
		return
	}

	sess.sendPrompt(textVal)
	w.chatScroll = 1 << 29
}

func (w *EbitengineWindow) stopChatTurn(c *WorkspaceClient) {
	if c == nil {
		return
	}
	ctx := w.chatContextFor(c)
	if ctx.sessionKey == uuid.Nil {
		return
	}
	w.chatMu.Lock()
	sess := w.activeChatSessionLocked(ctx.sessionKey)
	w.chatMu.Unlock()
	if sess != nil {
		go sess.stopTurn()
	}
}

func (w *EbitengineWindow) syncChatTerminalOutput(c *WorkspaceClient, manual bool) {}

func (w *EbitengineWindow) clearChatThread(c *WorkspaceClient) {
	w.startNewChatSession(c)
}

func (w *EbitengineWindow) closeAllChatSessions() {
	w.chatMu.Lock()
	sessions := w.chatSessions
	w.chatSessions = nil
	w.chatSessionOrder = nil
	w.workspaceActiveAgent = nil
	w.workspaceActiveAgentTab = nil
	watchCancel := w.rightFilesWatchCancel
	w.rightFilesWatchCancel = nil
	w.chatMu.Unlock()
	if watchCancel != nil {
		watchCancel()
	}
	for _, s := range sessions {
		if s != nil {
			s.close()
		}
	}
}

func wrapChatText(value string, face text.Face, maxWidth int) []string {
	if maxWidth <= 8 || value == "" || face == nil {
		return strings.Split(value, "\n")
	}
	var out []string
	for _, para := range strings.Split(value, "\n") {
		if para == "" {
			out = append(out, "")
			continue
		}
		runes := []rune(para)
		start := 0
		for start < len(runes) {
			end := start + 1
			lastSpace := -1
			for end <= len(runes) {
				if runes[end-1] == ' ' {
					lastSpace = end - 1
				}
				tw, _ := text.Measure(string(runes[start:end]), face, 0)
				if tw > float64(maxWidth) {
					if end > start+1 {
						if lastSpace > start {
							end = lastSpace
						} else {
							end--
						}
					}
					break
				}
				end++
			}
			if end > len(runes) {
				end = len(runes)
			}
			line := strings.TrimRight(string(runes[start:end]), " ")
			out = append(out, line)
			start = end
			for start < len(runes) && runes[start] == ' ' && lastSpace == end {
				start++
			}
		}
	}
	return out
}

type chatOptionChip struct {
	key    string
	label  string
	active bool
}

func buildProviderOptionChips(provider string, snap protocolSnapshot) []chatOptionChip {
	opts := snap.opts
	shortModel := func(m string) string {
		if m == "" {
			return "default"
		}
		if idx := strings.LastIndex(m, "/"); idx >= 0 && idx+1 < len(m) {
			m = m[idx+1:]
		}
		if len(m) > 14 {
			return m[:13] + "…"
		}
		return m
	}

	switch provider {
	case "pi":
		modelLbl := opts.model
		if modelLbl == "" {
			modelLbl = snap.model
		}
		if modelLbl == "" {
			modelLbl = "model"
		}
		thinkLbl := opts.thinking
		if thinkLbl == "" {
			thinkLbl = snap.thinking
		}
		if thinkLbl == "" {
			thinkLbl = "think"
		}
		return []chatOptionChip{
			{key: "model", label: shortModel(modelLbl) + " ▾", active: opts.model != "" || snap.model != ""},
			{key: "thinking", label: thinkLbl + " ▾", active: (opts.thinking != "" || snap.thinking != "") && thinkLbl != "off"},
		}
	case "claude":
		modelLbl := opts.model
		if modelLbl == "" {
			modelLbl = snap.model
		}
		effortLbl := opts.thinking
		if effortLbl == "" {
			effortLbl = snap.thinking
		}
		if effortLbl == "" {
			effortLbl = "effort"
		}
		permLbl := opts.permissionMode
		if permLbl == "" {
			permLbl = "default"
		}
		if permLbl == "bypassPermissions" {
			permLbl = "bypass"
		} else if permLbl == "acceptEdits" {
			permLbl = "edits"
		}
		return []chatOptionChip{
			{key: "model", label: shortModel(modelLbl) + " ▾", active: opts.model != "" || snap.model != ""},
			{key: "thinking", label: effortLbl + " ▾", active: opts.thinking != "" || snap.thinking != ""},
			{key: "permission", label: permLbl + " ▾", active: opts.permissionMode != "" && opts.permissionMode != "default"},
		}
	case "codex":
		modelLbl := opts.model
		if modelLbl == "" {
			modelLbl = snap.model
		}
		if modelLbl == "" {
			modelLbl = "model"
		}
		reasonLbl := opts.thinking
		if reasonLbl == "" {
			reasonLbl = snap.thinking
		}
		if reasonLbl == "" {
			reasonLbl = "effort"
		}
		sbLbl := opts.sandbox
		switch sbLbl {
		case "workspace-write", "":
			sbLbl = "ws-write"
		case "danger-full-access":
			sbLbl = "full"
		}
		return []chatOptionChip{
			{key: "model", label: shortModel(modelLbl) + " ▾", active: opts.model != "" || snap.model != ""},
			{key: "thinking", label: reasonLbl + " ▾", active: opts.thinking != "" || snap.thinking != ""},
			{key: "sandbox", label: sbLbl + " ▾", active: opts.sandbox != "" && opts.sandbox != "workspace-write"},
		}
	default:
		return nil
	}
}

func (w *EbitengineWindow) drawChatPanel(c *WorkspaceClient, dst *ebiten.Image, r image.Rectangle, titleHeight int) {
	if r.Empty() {
		w.chatRect = image.Rectangle{}
		w.chatListRect = image.Rectangle{}
		w.chatInputRect = image.Rectangle{}
		return
	}
	w.chatRect = r
	cfg := c.currentConfig()
	fg := configColor(cfg.Theme.UIForeground, 0xececef)
	chrome := configColor(cfg.Theme.ChromeBackground, 0x141416)
	sidebarBg := configColor(cfg.Theme.SidebarBackground, 0x19191b)
	panelBg := mixColor(chrome, sidebarBg, .55)
	surfaceBg := mixColor(panelBg, fg, .06)
	borderClr := mixColor(panelBg, fg, .11)
	muted := mixColor(panelBg, fg, .48)
	subtle := mixColor(panelBg, fg, .34)
	accent := configColor(cfg.Theme.Accent, 0x8eaeed)
	greenClr := color.NRGBA{R: 0x6c, G: 0xc8, B: 0x8a, A: 0xff}
	amberClr := color.NRGBA{R: 0xe5, G: 0x95, B: 0x4b, A: 0xff}
	errClr := configColor("#ef7d83", 0)

	// Background and crisp 1px left hairline divider.
	nativeRect(dst, r, panelBg)
	nativeRect(dst, image.Rect(r.Min.X, r.Min.Y, r.Min.X+1, r.Max.Y), borderClr)

	// Top bar: major right-panel category pills (Agent | Files | Preview) + close ×.
	// Emit hitTitlebar first so empty header space drags/maximizes the window identically
	// to the main titlebar, while tabs and the close button remain clickable on top.
	header := image.Rect(r.Min.X+1, r.Min.Y, r.Max.X, r.Min.Y+titleHeight)
	nativeRect(dst, image.Rect(header.Min.X, header.Max.Y-1, header.Max.X, header.Max.Y), borderClr)
	w.hit(c, header, hitTitlebar, uuid.Nil, "chat-header")

	btnH := w.dp(22)
	btnY := header.Min.Y + (header.Dy()-btnH)/2
	closeBtn := image.Rect(header.Max.X-w.dp(28), btnY, header.Max.X-w.dp(6), btnY+btnH)
	if w.mouse.In(closeBtn) {
		w.round(dst, closeBtn, w.dp(5), surfaceBg)
	}
	w.centeredLabel(dst, c, closeBtn, "×", 13, muted, false)
	w.hit(c, closeBtn, hitChatToggle, uuid.Nil, "chat-close")

	activeTab := w.currentRightPanelTab()
	tabSpecs := []struct {
		key   string
		label string
	}{
		{"agent", c.tr("Agent")},
		{"files", c.tr("Files")},
		{"preview", c.tr("Preview")},
	}
	px := header.Min.X + w.dp(10)
	maxTabX := closeBtn.Min.X - w.dp(6)
	for _, ts := range tabSpecs {
		pw := w.measureUIText(cfg.UI.UIFontFamily, 10.5, true, ts.label) + w.dp(16)
		if px+pw > maxTabX {
			break
		}
		pr := image.Rect(px, btnY, px+pw, btnY+btnH)
		selected := ts.key == activeTab
		if selected {
			w.round(dst, pr, w.dp(6), mixColor(panelBg, fg, .15))
			w.round(dst, pr.Inset(1), w.dp(5), mixColor(panelBg, fg, .08))
		} else if w.mouse.In(pr) {
			w.round(dst, pr, w.dp(6), surfaceBg)
		}
		clr := muted
		if selected {
			clr = fg
		}
		w.centeredLabel(dst, c, pr, ts.label, 10.5, clr, selected)
		w.hit(c, pr, hitRightPanelTab, uuid.Nil, ts.key)
		px = pr.Max.X + w.dp(4)
	}

	body := image.Rect(r.Min.X+1, header.Max.Y, r.Max.X, r.Max.Y)
	if activeTab == "files" {
		w.chatInputRect = image.Rectangle{}
		w.drawRightFilesTab(c, dst, body, panelBg, fg, muted, subtle, borderClr, accent)
		return
	}
	if activeTab == "preview" {
		w.chatInputRect = image.Rectangle{}
		w.drawRightPreviewTab(c, dst, body, panelBg, fg, muted, subtle, borderClr, accent)
		return
	}

	// --- Agent Tab ---
	ctx := w.chatContextFor(c)
	c.EnsureProviderAvailability(w.invalidateOutput)
	activeProvider := w.currentChatProviderFor(c)

	w.chatMu.Lock()
	sess := w.activeChatSessionLocked(ctx.sessionKey)
	w.chatMu.Unlock()

	snap := protocolSnapshot{opts: defaultOptionsForProvider(activeProvider)}
	tabShown := false
	if sess != nil {
		activeProvider = sess.provider
		snap = sess.snapshot()
		tabShown = sess.isTabVisible()
		if snap.autoScroll {
			w.chatScroll = 1 << 29
		}
	}

	// Agent sub-toolbar: [Provider ▾]   [>_] [+ New] [Resume ▾]
	subH := w.dp(30)
	subBar := image.Rect(body.Min.X, body.Min.Y, body.Max.X, body.Min.Y+subH)
	nativeRect(dst, image.Rect(subBar.Min.X, subBar.Max.Y-1, subBar.Max.X, subBar.Max.Y), borderClr)
	subBtnH := w.dp(20)
	subBtnY := subBar.Min.Y + (subH-subBtnH)/2

	provLabel := chatProviderDisplayName(activeProvider) + " ▾"
	provW := w.measureUIText(cfg.UI.UIFontFamily, 10.5, true, provLabel) + w.dp(14)
	provBtn := image.Rect(subBar.Min.X+w.dp(10), subBtnY, subBar.Min.X+w.dp(10)+provW, subBtnY+subBtnH)
	if w.mouse.In(provBtn) || (w.chatMenu != nil && w.chatMenu.kind == "provider") {
		w.round(dst, provBtn, w.dp(5), surfaceBg)
	}
	w.centeredLabel(dst, c, provBtn, provLabel, 10.5, fg, true)
	w.hit(c, provBtn, hitChatOption, uuid.Nil, "provider")

	resumeLabel := c.tr("Resume") + " ▾"
	resumeW := w.measureUIText(cfg.UI.UIFontFamily, 10, false, resumeLabel) + w.dp(14)
	resumeBtn := image.Rect(subBar.Max.X-w.dp(10)-resumeW, subBtnY, subBar.Max.X-w.dp(10), subBtnY+subBtnH)
	resumeClr := subtle
	if ctx.hasDefaultCWD {
		resumeClr = muted
		if w.mouse.In(resumeBtn) || (w.chatMenu != nil && w.chatMenu.kind == "resume") {
			w.round(dst, resumeBtn, w.dp(5), surfaceBg)
		}
		w.hit(c, resumeBtn, hitChatOption, uuid.Nil, "resume")
	}
	w.centeredLabel(dst, c, resumeBtn, resumeLabel, 10, resumeClr, false)

	newLabel := c.tr("+ New")
	newW := w.measureUIText(cfg.UI.UIFontFamily, 10, false, newLabel) + w.dp(12)
	newBtn := image.Rect(resumeBtn.Min.X-w.dp(4)-newW, subBtnY, resumeBtn.Min.X-w.dp(4), subBtnY+subBtnH)
	newClr := subtle
	if ctx.hasDefaultCWD {
		newClr = muted
		if w.mouse.In(newBtn) {
			w.round(dst, newBtn, w.dp(5), surfaceBg)
		}
		w.hit(c, newBtn, hitChatNewSession, uuid.Nil, "new-session")
	}
	w.centeredLabel(dst, c, newBtn, newLabel, 10, newClr, false)

	// Workspace interactive Agent PTY tab toggle button (>_).
	debugW := w.dp(24)
	debugBtn := image.Rect(newBtn.Min.X-w.dp(4)-debugW, subBtnY, newBtn.Min.X-w.dp(4), subBtnY+subBtnH)
	debugClr := subtle
	if sess != nil && snap.active {
		debugClr = muted
		if tabShown {
			w.round(dst, debugBtn, w.dp(5), mixColor(panelBg, accent, .20))
			debugClr = accent
		} else if w.mouse.In(debugBtn) {
			w.round(dst, debugBtn, w.dp(5), surfaceBg)
		}
		w.hit(c, debugBtn, hitChatDebugTUI, uuid.Nil, "agent-pty-tab")
	}
	w.centeredLabel(dst, c, debugBtn, ">_", 9.5, debugClr, tabShown)

	// Composer area pinned at the bottom.
	pad := w.dp(12)
	composerH := w.dp(96)
	composerOuter := image.Rect(r.Min.X+pad, r.Max.Y-pad-composerH, r.Max.X-pad, r.Max.Y-pad)
	w.chatInputRect = composerOuter

	// Optional waiting-user interactive TUI prompt banner (trust / approval / choice) or error/status banner.
	listBottom := composerOuter.Min.Y - w.dp(8)
	if snap.waitingPrompt != nil {
		wp := snap.waitingPrompt
		bannerH := w.dp(54)
		banner := image.Rect(r.Min.X+pad, listBottom-bannerH, r.Max.X-pad, listBottom)
		w.roundBordered(dst, banner, w.dp(8), max(1, w.dp(1)), mixColor(panelBg, amberClr, .45), mixColor(panelBg, amberClr, .12))
		w.sidebarLabel(dst, c, image.Rect(banner.Min.X+w.dp(10), banner.Min.Y+w.dp(5), banner.Max.X-w.dp(10), banner.Min.Y+w.dp(22)), wp.summary, 10.5, amberClr, true, "left")
		bx := banner.Min.X + w.dp(10)
		by := banner.Min.Y + w.dp(25)
		bh := w.dp(22)
		for _, ch := range wp.choices {
			bw := w.measureUIText(cfg.UI.UIFontFamily, 10, true, ch.label) + w.dp(14)
			if bx+bw > banner.Max.X-w.dp(8) {
				break
			}
			br := image.Rect(bx, by, bx+bw, by+bh)
			bBg := mixColor(panelBg, fg, .08)
			if w.mouse.In(br) {
				bBg = mixColor(panelBg, amberClr, .26)
			}
			w.round(dst, br, w.dp(5), mixColor(panelBg, amberClr, .35))
			w.round(dst, br.Inset(1), w.dp(4), bBg)
			w.centeredLabel(dst, c, br, ch.label, 10, fg, false)
			w.hit(c, br, hitChatTUIAction, uuid.Nil, ch.key)
			bx = br.Max.X + w.dp(6)
		}
		listBottom = banner.Min.Y - w.dp(6)
	} else if snap.lastError != "" {
		errH := w.dp(26)
		errRect := image.Rect(r.Min.X+pad, listBottom-errH, r.Max.X-pad, listBottom)
		w.round(dst, errRect, w.dp(6), mixColor(panelBg, errClr, .16))
		w.sidebarLabel(dst, c, errRect.Inset(w.dp(6)), snap.lastError, 10, errClr, false, "left")
		listBottom = errRect.Min.Y - w.dp(6)
	} else if snap.statusNote != "" {
		noteH := w.dp(22)
		noteRect := image.Rect(r.Min.X+pad, listBottom-noteH, r.Max.X-pad, listBottom)
		w.round(dst, noteRect, w.dp(6), mixColor(panelBg, accent, .14))
		w.sidebarLabel(dst, c, noteRect.Inset(w.dp(5)), snap.statusNote, 10, accent, false, "left")
		listBottom = noteRect.Min.Y - w.dp(6)
	}

	// Message feed area between sub-toolbar and composer.
	listRect := image.Rect(r.Min.X+1, subBar.Max.Y, r.Max.X, max(subBar.Max.Y, listBottom))
	w.chatListRect = listRect

	if !listRect.Empty() {
		var listImg *ebiten.Image
		if dst != nil {
			listImg = dst.SubImage(listRect.Intersect(dst.Bounds())).(*ebiten.Image)
		}
		if len(snap.messages) == 0 && !snap.running {
			provName := chatProviderDisplayName(activeProvider)
			midY := listRect.Min.Y + listRect.Dy()/2
			if !ctx.hasDefaultCWD && !snap.active {
				w.centeredLabel(listImg, c, image.Rect(listRect.Min.X+pad, midY-w.dp(42), listRect.Max.X-pad, midY-w.dp(22)), c.tr("Set workspace folder first"), 12.5, fg, true)
				w.centeredLabel(listImg, c, image.Rect(listRect.Min.X+pad, midY-w.dp(18), listRect.Max.X-pad, midY), c.tr("Right-click a terminal pane → Set as workspace folder"), 10, subtle, false)
				if ctx.focusedPane != uuid.Nil {
					btnW := w.dp(136)
					btnH := w.dp(26)
					bx0 := listRect.Min.X + (listRect.Dx()-btnW)/2
					by0 := midY + w.dp(10)
					setAction := image.Rect(bx0, by0, bx0+btnW, by0+btnH)
					w.round(listImg, setAction, w.dp(6), accent)
					w.centeredLabel(listImg, c, setAction, c.tr("Use current folder"), 10.5, panelBg, true)
					w.hit(c, setAction, hitChatSetDefaultCWD, ctx.focusedPane, ctx.sessionKey.String())
				}
			} else {
				dirLabel := ctx.cwdName
				if dirLabel == "" {
					dirLabel = "~"
				}
				w.centeredLabel(listImg, c, image.Rect(listRect.Min.X+pad, midY-w.dp(42), listRect.Max.X-pad, midY-w.dp(22)), c.trf("Start a %s session", provName), 12.5, fg, true)
				w.centeredLabel(listImg, c, image.Rect(listRect.Min.X+pad, midY-w.dp(18), listRect.Max.X-pad, midY), c.trf("Runs natively via %s protocol in %s", provName, dirLabel), 10, subtle, false)
				if !snap.active && ctx.hasDefaultCWD {
					btnW := w.dp(92)
					btnH := w.dp(26)
					gap := w.dp(8)
					totalW := btnW*2 + gap
					bx0 := listRect.Min.X + (listRect.Dx()-totalW)/2
					by0 := midY + w.dp(10)
					newAction := image.Rect(bx0, by0, bx0+btnW, by0+btnH)
					resAction := image.Rect(newAction.Max.X+gap, by0, newAction.Max.X+gap+btnW, by0+btnH)
					w.round(listImg, newAction, w.dp(6), accent)
					w.centeredLabel(listImg, c, newAction, c.tr("New session"), 10.5, panelBg, true)
					w.hit(c, newAction, hitChatNewSession, uuid.Nil, "new-session-cta")
					w.round(listImg, resAction, w.dp(6), borderClr)
					w.round(listImg, resAction.Inset(1), w.dp(5), surfaceBg)
					w.centeredLabel(listImg, c, resAction, c.tr("Resume")+" ▾", 10.5, fg, false)
					w.hit(c, resAction, hitChatOption, uuid.Nil, "resume")
				}
			}
			w.chatContentHeight = 0
			w.chatScroll = 0
		} else {
			var msgFace, monoFace text.Face
			lineH := w.dp(17)
			monoLineH := w.dp(15)
			if w.fonts != nil {
				msgFace = w.fonts.face(cfg.UI.UIFontFamily, float64(w.dp(11.5)), false, false, false)
				lineH = max(w.dp(17), int(msgFace.Metrics().HAscent+msgFace.Metrics().HDescent)+w.dp(5))
				monoFam := cfg.Terminal.FontFamily
				if monoFam == "" {
					monoFam = cfg.UI.UIFontFamily
				}
				monoFace = w.fonts.face(monoFam, float64(w.dp(10)), true, false, false)
				monoLineH = max(w.dp(14), int(monoFace.Metrics().HAscent+monoFace.Metrics().HDescent)+w.dp(3))
			}
			innerW := max(w.dp(60), listRect.Dx()-2*pad)
			bubblePadX, bubblePadY := w.dp(11), w.dp(8)
			msgGap := w.dp(10)
			toolHeaderH := w.dp(22)
			bodyClr := mixColor(fg, panelBg, .06)
			mdStyle := mdRenderStyle{
				uiFamily:   cfg.UI.UIFontFamily,
				monoFamily: cfg.Terminal.FontFamily,
				baseSize:   11.5,
				bodyClr:    bodyClr,
				boldClr:    fg,
				mutedClr:   muted,
				codeFg:     mixColor(fg, accent, .28),
				codeBg:     mixColor(panelBg, fg, .08),
				codeBorder: mixColor(panelBg, fg, .15),
				accentClr:  accent,
			}

			type renderedToolEntry struct {
				call     chatToolCall
				outLines []string
				h        int
			}
			type renderedMsg struct {
				msgIdx      int
				msg         chatMessage
				lines       []string
				mdBlocks    []mdLayoutBlock
				toolEntries []renderedToolEntry
				h           int
			}
			items := make([]renderedMsg, 0, len(snap.messages))
			totalH := pad
			for idx, m := range snap.messages {
				if m.role != "tool" && strings.TrimSpace(m.text) == "" {
					continue
				}
				switch m.role {
				case "tool":
					h := toolHeaderH
					var entries []renderedToolEntry
					if m.expanded && len(m.tools) > 0 {
						cardInnerW := max(w.dp(50), innerW-w.dp(20))
						h += w.dp(10)
						for _, tc := range m.tools {
							eh := w.dp(19)
							var outLines []string
							if tc.output != "" {
								outLines = wrapChatText(tc.output, monoFace, cardInnerW)
								if len(outLines) > 6 {
									outLines = append(outLines[:6], "…")
								}
								eh += len(outLines)*monoLineH + w.dp(4)
							}
							entries = append(entries, renderedToolEntry{call: tc, outLines: outLines, h: eh})
							h += eh + w.dp(4)
						}
						h += w.dp(4)
					}
					items = append(items, renderedMsg{msgIdx: idx, msg: m, toolEntries: entries, h: h})
					totalH += h + w.dp(6)
				case "user":
					maxW := max(w.dp(60), int(float64(innerW)*0.84)-2*bubblePadX)
					lines := wrapChatText(strings.TrimSpace(m.text), msgFace, maxW)
					h := len(lines)*lineH + 2*bubblePadY
					if !m.timestamp.IsZero() {
						h += w.dp(15)
					}
					items = append(items, renderedMsg{msgIdx: idx, msg: m, lines: lines, h: h})
					totalH += h + msgGap
				default:
					mdBlocks, mdH := w.layoutMarkdown(m.text, mdStyle, innerW-w.dp(4))
					if mdH <= 0 {
						continue
					}
					items = append(items, renderedMsg{msgIdx: idx, msg: m, mdBlocks: mdBlocks, h: mdH + w.dp(2)})
					totalH += mdH + w.dp(2) + msgGap
				}
			}
			if snap.running {
				totalH += w.dp(24)
			}
			totalH += pad
			w.chatContentHeight = totalH
			maxScroll := max(0, totalH-listRect.Dy())
			w.chatScroll = min(max(0, w.chatScroll), maxScroll)

			y := listRect.Min.Y + pad - w.chatScroll
			userBubbleBg := mixColor(panelBg, fg, .09)
			userBubbleBorder := mixColor(panelBg, fg, .15)
			hitStart := len(c.hitRegions)

			for _, it := range items {
				boxTop := y
				boxBottom := y + it.h
				gap := msgGap
				if it.msg.role == "tool" {
					gap = w.dp(6)
				}
				if boxBottom >= listRect.Min.Y && boxTop <= listRect.Max.Y {
					switch it.msg.role {
					case "tool":
						hdrRect := image.Rect(listRect.Min.X+pad, boxTop, listRect.Max.X-pad, boxTop+toolHeaderH)
						if w.mouse.In(hdrRect) && hdrRect.Overlaps(listRect) && w.chatMenu == nil {
							w.round(listImg, hdrRect, w.dp(6), surfaceBg)
						}
						dotClr := subtle
						anyRunning, anyErr := false, false
						for _, tc := range it.msg.tools {
							if !tc.done {
								anyRunning = true
							}
							if tc.isError {
								anyErr = true
							}
						}
						if anyErr {
							dotClr = errClr
						} else if anyRunning {
							dotClr = amberClr
						}
						if listImg != nil {
							cy := float32(hdrRect.Min.Y + hdrRect.Dy()/2)
							if anyRunning {
								vector.FillCircle(listImg, float32(hdrRect.Min.X+w.dp(6)), cy, float32(max(2, w.dp(2.5))), dotClr, true)
							} else {
								vector.StrokeCircle(listImg, float32(hdrRect.Min.X+w.dp(6)), cy, float32(max(2, w.dp(2.5))), float32(max(1, int(w.scale+.5))), dotClr, true)
							}
						}
						chevron := " ›"
						if it.msg.expanded {
							chevron = " ⌄"
						}
						w.sidebarLabel(listImg, c, image.Rect(hdrRect.Min.X+w.dp(16), hdrRect.Min.Y, hdrRect.Max.X-w.dp(4), hdrRect.Max.Y), it.msg.text+chevron, 10.5, muted, false, "left")
						w.hit(c, hdrRect, hitChatToolToggle, uuid.Nil, strconv.Itoa(it.msgIdx))

						if it.msg.expanded && len(it.toolEntries) > 0 {
							card := image.Rect(listRect.Min.X+pad, hdrRect.Max.Y+w.dp(4), listRect.Max.X-pad, boxBottom)
							w.round(listImg, card, w.dp(7), mdStyle.codeBorder)
							w.round(listImg, card.Inset(1), w.dp(6), mdStyle.codeBg)
							ey := card.Min.Y + w.dp(6)
							for _, ent := range it.toolEntries {
								statusGlyph, stClr := "✓", greenClr
								if !ent.call.done {
									statusGlyph, stClr = "●", amberClr
								} else if ent.call.isError {
									statusGlyph, stClr = "✗", errClr
								}
								rowTop := ey
								w.centeredLabel(listImg, c, image.Rect(card.Min.X+w.dp(6), rowTop, card.Min.X+w.dp(18), rowTop+w.dp(16)), statusGlyph, 9.5, stClr, true)
								nameW := min(w.dp(110), w.measureUIText(cfg.UI.UIFontFamily, 10, true, ent.call.name)+w.dp(6))
								w.sidebarLabel(listImg, c, image.Rect(card.Min.X+w.dp(20), rowTop, card.Min.X+w.dp(20)+nameW, rowTop+w.dp(16)), ent.call.name, 10, fg, true, "left")
								if ent.call.summary != "" {
									sumX := card.Min.X + w.dp(24) + nameW
									if sumX < card.Max.X-w.dp(8) {
										w.sidebarLabel(listImg, c, image.Rect(sumX, rowTop, card.Max.X-w.dp(8), rowTop+w.dp(16)), ent.call.summary, 9.5, muted, false, "left")
									}
								}
								if len(ent.outLines) > 0 && monoFace != nil && listImg != nil {
									oy := rowTop + w.dp(18)
									for _, ol := range ent.outLines {
										op := &text.DrawOptions{}
										op.GeoM.Translate(float64(card.Min.X+w.dp(20)), float64(oy))
										op.ColorScale.ScaleWithColor(subtle)
										text.Draw(listImg, ol, monoFace, op)
										oy += monoLineH
									}
								}
								ey += ent.h + w.dp(4)
							}
						}
					case "user":
						bw := w.dp(48)
						for _, ln := range it.lines {
							var tw float64
							if msgFace != nil {
								tw, _ = text.Measure(ln, msgFace, 0)
							} else {
								tw = float64(len([]rune(ln)) * w.dp(7))
							}
							bw = max(bw, int(tw)+2*bubblePadX+w.dp(4))
						}
						bw = min(bw, int(float64(innerW)*0.86))
						bx1 := listRect.Max.X - pad
						bx0 := max(listRect.Min.X+pad, bx1-bw)
						bubbleTop := boxTop
						if !it.msg.timestamp.IsZero() {
							meta := it.msg.timestamp.Format("15:04")
							w.sidebarLabel(listImg, c, image.Rect(bx0, boxTop, bx1, boxTop+w.dp(13)), meta, 9.5, subtle, false, "right")
							bubbleTop = boxTop + w.dp(15)
						}
						bubble := image.Rect(bx0, bubbleTop, bx1, boxBottom)
						w.round(listImg, bubble, w.dp(10), userBubbleBorder)
						w.round(listImg, bubble.Inset(1), w.dp(9), userBubbleBg)
						ly := bubble.Min.Y + bubblePadY
						for _, ln := range it.lines {
							w.label(listImg, c, image.Rect(bubble.Min.X+bubblePadX, ly, bubble.Max.X-bubblePadX, ly+lineH), ln, 11.5, fg, false)
							ly += lineH
						}
					default:
						bx0 := listRect.Min.X + pad
						bx1 := listRect.Max.X - pad
						w.drawMarkdownBlocks(listImg, c, it.mdBlocks, mdStyle, bx0, bx1, boxTop)
					}
				}
				y = boxBottom + gap
			}

			for i := hitStart; i < len(c.hitRegions); i++ {
				c.hitRegions[i].Rect = c.hitRegions[i].Rect.Intersect(listRect)
			}

			if snap.running && y <= listRect.Max.Y {
				runRect := image.Rect(listRect.Min.X+pad, y, listRect.Max.X-pad, y+w.dp(20))
				if listImg != nil {
					vector.FillCircle(listImg, float32(runRect.Min.X+w.dp(4)), float32(runRect.Min.Y+runRect.Dy()/2), float32(max(2, w.dp(2.5))), greenClr, true)
				}
				w.sidebarLabel(listImg, c, image.Rect(runRect.Min.X+w.dp(13), runRect.Min.Y, runRect.Max.X, runRect.Max.Y), c.tr("Working…"), 10.5, muted, false, "left")
			}

			if maxScroll > 0 && listImg != nil {
				barW := max(2, w.dp(3))
				barH := max(w.dp(20), listRect.Dy()*listRect.Dy()/totalH)
				barY := listRect.Min.Y + (listRect.Dy()-barH)*w.chatScroll/maxScroll
				bar := image.Rect(listRect.Max.X-barW-w.dp(3), barY, listRect.Max.X-w.dp(3), barY+barH)
				w.round(listImg, bar, barW/2, mixColor(panelBg, fg, .22))
			}
		}
	}

	// Draw bottom composer box (disabled until user clicks + New or Resume).
	composerEnabled := snap.active
	if !composerEnabled && w.chatFocused {
		w.chatFocused = false
	}
	compBorder := configColor(cfg.Theme.InactivePaneBorder, 0x232328)
	if composerEnabled && w.chatFocused && w.isFocused() {
		compBorder = configColor(cfg.Theme.ActivePaneBorder, 0x484854)
	}
	compFill := mixColor(panelBg, fg, .04)
	if !composerEnabled {
		compFill = mixColor(panelBg, fg, .02)
	}
		w.roundBordered(dst, composerOuter, w.dp(10), max(1, w.dp(1)), compBorder, compFill)

	toolbarH := w.dp(30)
	inputArea := image.Rect(composerOuter.Min.X+w.dp(10), composerOuter.Min.Y+w.dp(8), composerOuter.Max.X-w.dp(10), composerOuter.Max.Y-toolbarH)
	if composerEnabled {
		w.hit(c, composerOuter, hitChatField, uuid.Nil, "chat-input")
	}

	rawText := w.chatEditor.Text()
	displayText := rawText
	if composerEnabled && w.chatFocused && w.composition != "" {
		caret, _ := w.chatEditor.Selection()
		runes := []rune(rawText)
		caret = min(max(0, caret), len(runes))
		displayText = string(runes[:caret]) + w.composition + string(runes[caret:])
	}

	var inputFace text.Face
	inputLineH := w.dp(15)
	if w.fonts != nil {
		inputFace = w.fonts.face(cfg.UI.UIFontFamily, float64(w.dp(11.5)), false, false, false)
		inputLineH = max(w.dp(15), int(inputFace.Metrics().HAscent+inputFace.Metrics().HDescent)+w.dp(3))
	}
	if !composerEnabled {
		msg := c.tr("Click + New or Resume to start…")
		if !ctx.hasDefaultCWD {
			msg = c.tr("Set workspace folder to start…")
		}
		w.label(dst, c, inputArea, msg, 11, subtle, false)
	} else if displayText == "" {
		placeholder := c.trf("Message %s…", chatProviderDisplayName(activeProvider))
		w.label(dst, c, inputArea, placeholder, 11.5, subtle, false)
	} else {
		lines := wrapChatText(displayText, inputFace, inputArea.Dx())
		maxVisible := max(1, inputArea.Dy()/inputLineH)
		if len(lines) > maxVisible {
			lines = lines[len(lines)-maxVisible:]
		}
		ly := inputArea.Min.Y
		for _, ln := range lines {
			w.label(dst, c, image.Rect(inputArea.Min.X, ly, inputArea.Max.X, ly+inputLineH), ln, 11.5, fg, false)
			ly += inputLineH
		}
	}
	// Draw composer cursor matching Terminal.CursorStyle & Terminal.CursorBlink settings.
	cursorBlinkOn := !cfg.Terminal.CursorBlink || time.Now().UnixMilli()/530%2 == 0 || w.composition != ""
	if composerEnabled && w.chatFocused && w.isFocused() && dst != nil && cursorBlinkOn {
		caret, _ := w.chatEditor.Selection()
		runes := []rune(rawText)
		caret = min(max(0, caret), len(runes))
		prefix := string(runes[:caret]) + w.composition
		lines := wrapChatText(prefix, inputFace, inputArea.Dx())
		lastLine := ""
		if len(lines) > 0 {
			lastLine = lines[len(lines)-1]
		}
		rowIdx := max(0, len(lines)-1)
		maxVisible := max(1, inputArea.Dy()/inputLineH)
		if rowIdx >= maxVisible {
			rowIdx = maxVisible - 1
		}
		var tw float64
		caretW := w.dp(7)
		if inputFace != nil {
			tw, _ = text.Measure(lastLine, inputFace, 0)
			if mw, _ := text.Measure("m", inputFace, 0); mw > 2 {
				caretW = int(mw)
			}
		}
		cx := min(inputArea.Max.X-2, inputArea.Min.X+int(tw))
		cy := inputArea.Min.Y + rowIdx*inputLineH
		caretBot := min(inputArea.Max.Y, cy+inputLineH-w.dp(2))
		cursorClr := configColor(cfg.Theme.CursorBackground, 0xe4e4e7)
		switch cfg.Terminal.CursorStyle {
		case "bar":
			nativeRect(dst, image.Rect(cx, cy, min(inputArea.Max.X, cx+max(1, w.dp(2))), caretBot), cursorClr)
		case "underline":
			nativeRect(dst, image.Rect(cx, max(cy, caretBot-w.dp(2)), min(inputArea.Max.X, cx+caretW), caretBot), cursorClr)
		default: // "block"
			blockRect := image.Rect(cx, cy, min(inputArea.Max.X, cx+caretW), caretBot)
			nativeRect(dst, blockRect, cursorClr)
			if caret < len(runes) && inputFace != nil {
				ch := string(runes[caret])
				op := &text.DrawOptions{}
				op.GeoM.Translate(float64(cx), float64(cy))
				op.ColorScale.ScaleWithColor(configColor(cfg.Theme.CursorForeground, 0x121214))
				text.Draw(dst, ch, inputFace, op)
			}
		}
	}

	// Composer bottom toolbar: left per-agent native option dropdown chips, right Send (↑) / Stop (■).
	barY := composerOuter.Max.Y - toolbarH
	sendSize := w.dp(22)
	sendRect := image.Rect(composerOuter.Max.X-w.dp(8)-sendSize, barY+(toolbarH-sendSize)/2, composerOuter.Max.X-w.dp(8), barY+(toolbarH+sendSize)/2)
	if snap.running {
		w.round(dst, sendRect, sendSize/2, errClr)
		w.centeredLabel(dst, c, sendRect, "■", 9, panelBg, true)
		w.hit(c, sendRect, hitChatStop, uuid.Nil, "chat-stop")
	} else {
		hasText := composerEnabled && strings.TrimSpace(rawText) != ""
		sendBg := mixColor(compFill, fg, .08)
		sendFg := subtle
		if hasText {
			sendBg = fg
			sendFg = panelBg
		}
		w.round(dst, sendRect, sendSize/2, sendBg)
		w.centeredLabel(dst, c, sendRect, "↑", 12, sendFg, true)
		if composerEnabled {
			w.hit(c, sendRect, hitChatSend, uuid.Nil, "chat-send")
		}
	}

	chips := buildProviderOptionChips(activeProvider, snap)
	cx := composerOuter.Min.X + w.dp(8)
	maxChipX := sendRect.Min.X - w.dp(6)
	chipH := w.dp(20)
	chipY := barY + (toolbarH-chipH)/2
	for _, ch := range chips {
		cw := w.measureUIText(cfg.UI.UIFontFamily, 9.5, false, ch.label) + w.dp(12)
		if cx+cw > maxChipX {
			break
		}
		cr := image.Rect(cx, chipY, cx+cw, chipY+chipH)
		menuOpen := w.chatMenu != nil && w.chatMenu.kind == ch.key
		chipBg := mixColor(compFill, fg, .05)
		chipClr := muted
		if menuOpen || ch.active {
			chipBg = mixColor(compFill, accent, .16)
			chipClr = accent
		} else if w.mouse.In(cr) {
			chipBg = mixColor(compFill, fg, .10)
			chipClr = fg
		}
		w.round(dst, cr, w.dp(5), chipBg)
		w.centeredLabel(dst, c, cr, ch.label, 9.5, chipClr, false)
		w.hit(c, cr, hitChatOption, uuid.Nil, ch.key)
		cx = cr.Max.X + w.dp(4)
	}

	// Render active dropdown menu on top of everything in the right panel.
	if w.chatMenu != nil && len(w.chatMenu.items) > 0 {
		w.drawChatDropdownMenu(c, dst, r, panelBg, fg, muted, subtle, borderClr, accent)
	}
}

func (w *EbitengineWindow) drawChatDropdownMenu(c *WorkspaceClient, dst *ebiten.Image, panelRect image.Rectangle, panelBg, fg, muted, subtle, borderClr, accent color.NRGBA) {
	menu := w.chatMenu
	if menu == nil || len(menu.items) == 0 {
		return
	}
	rowH := w.dp(26)
	padY := w.dp(4)
	visibleRows := min(len(menu.items), 10)
	menuH := visibleRows*rowH + 2*padY
	menuW := min(max(w.dp(160), panelRect.Dx()-w.dp(24)), w.dp(260))
	if menu.kind == "resume" || menu.kind == "model" {
		menuW = min(max(w.dp(200), panelRect.Dx()-w.dp(20)), w.dp(300))
	}

	x0 := menu.anchor.Min.X
	if x0+menuW > panelRect.Max.X-w.dp(8) {
		x0 = panelRect.Max.X - w.dp(8) - menuW
	}
	if x0 < panelRect.Min.X+w.dp(8) {
		x0 = panelRect.Min.X + w.dp(8)
	}
	var y0 int
	if menu.upward {
		y0 = menu.anchor.Min.Y - w.dp(4) - menuH
		if y0 < panelRect.Min.Y+w.dp(8) {
			y0 = panelRect.Min.Y + w.dp(8)
		}
	} else {
		y0 = menu.anchor.Max.Y + w.dp(4)
		if y0+menuH > panelRect.Max.Y-w.dp(8) {
			y0 = max(panelRect.Min.Y+w.dp(8), panelRect.Max.Y-w.dp(8)-menuH)
		}
	}
	box := image.Rect(x0, y0, x0+menuW, y0+menuH)
	menu.rect = box
	menuBg := mixColor(panelBg, fg, .06)
	menuBorder := mixColor(panelBg, fg, .18)
	w.round(dst, box, w.dp(8), menuBorder)
	w.round(dst, box.Inset(1), w.dp(7), menuBg)

	viewport := image.Rect(box.Min.X+w.dp(2), box.Min.Y+padY, box.Max.X-w.dp(2), box.Max.Y-padY)
	totalH := len(menu.items) * rowH
	menu.contentHeight = totalH
	maxScroll := max(0, totalH-viewport.Dy())
	menu.scroll = min(max(0, menu.scroll), maxScroll)

	var vpImg *ebiten.Image
	if dst != nil && !viewport.Empty() {
		vpImg = dst.SubImage(viewport.Intersect(dst.Bounds())).(*ebiten.Image)
	}
	hitStart := len(c.hitRegions)
	rightInset := w.dp(4)
	if maxScroll > 0 {
		rightInset = w.dp(9)
	}
	for i, it := range menu.items {
		ry := viewport.Min.Y + i*rowH - menu.scroll
		row := image.Rect(box.Min.X+w.dp(4), ry, box.Max.X-rightInset, ry+rowH)
		if row.Max.Y < viewport.Min.Y || row.Min.Y > viewport.Max.Y {
			continue
		}
		if !it.disabled && w.mouse.In(row) && row.Overlaps(viewport) {
			w.round(vpImg, row, w.dp(5), mixColor(menuBg, fg, .09))
		}
		if it.selected {
			w.centeredLabel(vpImg, c, image.Rect(row.Min.X+w.dp(2), row.Min.Y, row.Min.X+w.dp(18), row.Max.Y), "✓", 10, accent, true)
		}
		lblMaxX := row.Max.X - w.dp(8)
		if it.sub != "" {
			subW := min(w.dp(82), row.Dx()/3)
			w.sidebarLabel(vpImg, c, image.Rect(row.Max.X-w.dp(6)-subW, row.Min.Y, row.Max.X-w.dp(6), row.Max.Y), it.sub, 9.5, subtle, false, "right")
			lblMaxX = row.Max.X - w.dp(10) - subW
		}
		lblClr := fg
		if it.disabled {
			lblClr = subtle
		} else if it.selected {
			lblClr = accent
		}
		w.sidebarLabel(vpImg, c, image.Rect(row.Min.X+w.dp(18), row.Min.Y, max(row.Min.X+w.dp(18), lblMaxX), row.Max.Y), it.label, 10.5, lblClr, it.selected, "left")
		w.hit(c, row, hitChatMenuItem, uuid.Nil, strconv.Itoa(i))
	}
	for i := hitStart; i < len(c.hitRegions); i++ {
		c.hitRegions[i].Rect = c.hitRegions[i].Rect.Intersect(viewport)
	}
	if maxScroll > 0 && vpImg != nil {
		barW := max(2, w.dp(3))
		barH := max(w.dp(18), viewport.Dy()*viewport.Dy()/totalH)
		barY := viewport.Min.Y + (viewport.Dy()-barH)*menu.scroll/maxScroll
		bar := image.Rect(box.Max.X-barW-w.dp(3), barY, box.Max.X-w.dp(3), barY+barH)
		w.round(vpImg, bar, barW/2, mixColor(menuBg, fg, .25))
	}
}
