package goui

import (
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/google/uuid"
)

func TestHostPaletteAssignsDistinctColorsPerHost(t *testing.T) {
	theme := goconfig.Default().Theme
	localID := uuid.New()
	remoteA := uuid.New()
	remoteB := uuid.New()
	remoteC := uuid.New()

	hosts := []nativeHost{
		{entry: ConnectionEntry{ID: localID, Name: "Local", Kind: "local", Status: "connected"}},
		{entry: ConnectionEntry{ID: remoteA, Name: "dev-a", Kind: "remote", Status: "connected"}},
		{entry: ConnectionEntry{ID: remoteB, Name: "dev-b", Kind: "remote", Status: "connected"}},
		{entry: ConnectionEntry{ID: remoteC, Name: "dev-c", Kind: "remote", Status: "connected"}},
	}

	palette := buildHostPalette(hosts, theme)
	seen := make(map[color.NRGBA]uuid.UUID)
	for _, h := range hosts {
		clr := hostAccentColor(h.entry, palette, false, theme)
		if prev, dup := seen[clr]; dup {
			t.Fatalf("expected distinct colors per host, got duplicate %v for %s and %s", clr, prev, h.entry.ID)
		}
		seen[clr] = h.entry.ID
	}

	offlineClr := hostAccentColor(hosts[1].entry, palette, true, theme)
	wantOffline := configColor(theme.SidebarConnectionOfflineColor, 0xef7d83)
	if offlineClr != wantOffline {
		t.Fatalf("expected offline color %v, got %v", wantOffline, offlineClr)
	}
}

func TestDisconnectConfirmDialogFlow(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	localView := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	localConn := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: localConn, Name: "Local", Kind: "local", Status: "connected"}, localView, nil, true); err != nil {
		t.Fatal(err)
	}

	remoteView := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	remoteConn := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: remoteConn, Name: "prod-box", Kind: "remote", Status: "connected"}, remoteView, nil, false); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, scale: 1, size: image.Pt(1000, 700), views: map[*WorkspaceClient]*nativeView{}}

	// Local host cannot be disconnected.
	w.requestDisconnectConnection(localView, localConn)
	if w.disconnectConfirm != nil {
		t.Fatalf("expected no disconnect prompt for local host, got %#v", w.disconnectConfirm)
	}

	// Clicking disconnect on remote opens confirmation without removing connection.
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, image.Rect(0, 0, 260, 700), color.NRGBA{A: 255})
	var discHit *automationHit
	for i := range localView.hitRegions {
		if localView.hitRegions[i].Kind == hitDisconnectConnection && localView.hitRegions[i].ID == remoteConn {
			h := localView.hitRegions[i]
			discHit = &h
			break
		}
	}
	if discHit == nil {
		t.Fatal("expected hitDisconnectConnection for remote host pill")
	}
	pt := image.Pt((discHit.Rect.Min.X+discHit.Rect.Max.X)/2, (discHit.Rect.Min.Y+discHit.Rect.Max.Y)/2)
	w.pointerDown(localView, pt, 1)
	w.pointerUp(localView, pt)

	if w.disconnectConfirm == nil || w.disconnectConfirm.ID != remoteConn || w.disconnectConfirm.Name != "prod-box" {
		t.Fatalf("expected disconnect confirmation for prod-box, got %#v", w.disconnectConfirm)
	}
	if len(w.hosts()) != 2 {
		t.Fatalf("expected connection to remain until confirmed, got %d entries", len(w.hosts()))
	}

	// Escape cancels without disconnecting.
	if !w.key(localView, "escape") || w.disconnectConfirm != nil {
		t.Fatalf("expected Escape to cancel disconnect confirmation, got %#v", w.disconnectConfirm)
	}
	if len(w.hosts()) != 2 {
		t.Fatalf("expected connection to remain after cancel, got %d entries", len(w.hosts()))
	}

	// Re-open, draw modal, and confirm via Enter.
	w.requestDisconnectConnection(localView, remoteConn)
	localView.hitRegions = nil
	w.drawDisconnectConfirm(localView, nil)
	hasConfirm, hasCancel := false, false
	for _, h := range localView.hitRegions {
		if h.Kind == hitDisconnectConfirm {
			hasConfirm = true
		}
		if h.Kind == hitDisconnectCancel {
			hasCancel = true
		}
	}
	if !hasConfirm || !hasCancel {
		t.Fatalf("expected confirm and cancel hit regions, got confirm=%v cancel=%v", hasConfirm, hasCancel)
	}

	if !w.key(localView, "enter") || w.disconnectConfirm != nil {
		t.Fatalf("expected Enter to confirm disconnect, got %#v", w.disconnectConfirm)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(w.hosts()) == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected remote connection to be removed after confirmation, still have %d entries", len(w.hosts()))
}

func TestWorkspaceContextMenuActions(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	localView := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	localModel := gomodel.New()
	localWS := localModel.CreateWorkspace("alpha")
	_, _, _ = localModel.CreateTab(localWS, "shell", true)
	localView.state = localModel.Dump()
	localConn := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: localConn, Name: "Local", Kind: "local", Status: "connected"}, localView, nil, true); err != nil {
		t.Fatal(err)
	}

	remoteView := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	remoteModel := gomodel.New()
	remoteWS := remoteModel.CreateWorkspace("beta")
	_, _, _ = remoteModel.CreateTab(remoteWS, "shell", true)
	remoteView.state = remoteModel.Dump()
	remoteConn := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: remoteConn, Name: "gpu-box", Kind: "remote", Status: "connected"}, remoteView, nil, false); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, scale: 1, size: image.Pt(1000, 700), views: map[*WorkspaceClient]*nativeView{}}
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, image.Rect(0, 0, 260, 700), color.NRGBA{A: 255})

	var localHit, remoteHit *automationHit
	for i := range localView.hitRegions {
		h := localView.hitRegions[i]
		if h.Kind == hitWorkspace && h.ID == localWS {
			cp := h
			localHit = &cp
		}
		if h.Kind == hitWorkspace && h.ID == remoteWS {
			cp := h
			remoteHit = &cp
		}
	}
	if localHit == nil || remoteHit == nil {
		t.Fatalf("expected both local and remote workspace hits, got local=%v remote=%v", localHit, remoteHit)
	}

	// Right-click local workspace: should offer rename, new tab, close (not disconnect).
	localPt := image.Pt((localHit.Rect.Min.X+localHit.Rect.Max.X)/2, (localHit.Rect.Min.Y+localHit.Rect.Max.Y)/2)
	if !w.tryOpenContextMenu(localView, localPt) || w.contextMenu == nil || w.contextMenu.kind != "workspace" {
		t.Fatalf("expected workspace context menu on local right-click, got %#v", w.contextMenu)
	}
	localView.hitRegions = nil
	w.drawContextMenu(localView, nil)
	actions := map[string]bool{}
	for _, h := range localView.hitRegions {
		if h.Kind == hitContextMenuAction {
			actions[h.Label] = true
		}
	}
	if !actions["ws-rename"] || !actions["ws-new-tab"] || !actions["ws-close"] || actions["ws-disconnect"] {
		t.Fatalf("unexpected local workspace menu actions: %#v", actions)
	}

	// Trigger rename from context menu.
	w.handleContextMenuAction(localView, "ws-rename")
	if w.view(localView).rename == nil || w.view(localView).rename.id != localWS {
		t.Fatalf("expected rename dialog for local workspace, got %#v", w.view(localView).rename)
	}
	w.view(localView).rename = nil

	// Re-draw sidebar and right-click remote workspace: should also offer ws-disconnect.
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, image.Rect(0, 0, 260, 700), color.NRGBA{A: 255})
	remotePt := image.Pt((remoteHit.Rect.Min.X+remoteHit.Rect.Max.X)/2, (remoteHit.Rect.Min.Y+remoteHit.Rect.Max.Y)/2)
	if !w.tryOpenContextMenu(localView, remotePt) || w.contextMenu == nil || !w.contextMenu.isRemote {
		t.Fatalf("expected remote workspace context menu, got %#v", w.contextMenu)
	}
	localView.hitRegions = nil
	w.drawContextMenu(localView, nil)
	actions = map[string]bool{}
	for _, h := range localView.hitRegions {
		if h.Kind == hitContextMenuAction {
			actions[h.Label] = true
		}
	}
	if !actions["ws-rename"] || !actions["ws-close"] || !actions["ws-disconnect"] {
		t.Fatalf("unexpected remote workspace menu actions: %#v", actions)
	}

	// Trigger close workspace on remote: activates remote connection and opens close confirmation.
	w.handleContextMenuAction(localView, "ws-close")
	if remoteView.workspaceClose == nil || remoteView.workspaceClose.ID != remoteWS {
		t.Fatalf("expected workspaceClose confirmation on remote view, got %#v", remoteView.workspaceClose)
	}
	remoteView.workspaceClose = nil

	// Trigger disconnect from remote workspace menu: opens disconnect confirmation dialog.
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, image.Rect(0, 0, 260, 700), color.NRGBA{A: 255})
	if !w.tryOpenContextMenu(localView, remotePt) {
		t.Fatal("expected context menu to reopen")
	}
	w.handleContextMenuAction(localView, "ws-disconnect")
	if w.disconnectConfirm == nil || w.disconnectConfirm.ID != remoteConn {
		t.Fatalf("expected disconnect confirmation from workspace menu, got %#v", w.disconnectConfirm)
	}
}

func TestWorkspaceDragBottomToFrontAcrossHosts(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	localView := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	localModel := gomodel.New()
	l1 := localModel.CreateWorkspace("L1")
	l2 := localModel.CreateWorkspace("L2")
	localView.state = localModel.Dump()
	localConn := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: localConn, Name: "Local", Kind: "local", Status: "connected"}, localView, nil, true); err != nil {
		t.Fatal(err)
	}

	remoteView := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	remoteModel := gomodel.New()
	r1 := remoteModel.CreateWorkspace("R1")
	r2 := remoteModel.CreateWorkspace("R2")
	remoteView.state = remoteModel.Dump()
	remoteConn := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: remoteConn, Name: "build-box", Kind: "remote", Status: "connected"}, remoteView, nil, false); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, scale: 1, size: image.Pt(1000, 700), views: map[*WorkspaceClient]*nativeView{}}
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, image.Rect(0, 0, 260, 700), color.NRGBA{A: 255})

	if len(w.sidebarWorkspaceCards) != 4 {
		t.Fatalf("expected 4 workspace cards, got %d", len(w.sidebarWorkspaceCards))
	}
	firstCard := w.sidebarWorkspaceCards[0]
	lastCard := w.sidebarWorkspaceCards[3]
	if firstCard.key.wsID != l1 || lastCard.key.wsID != r2 {
		t.Fatalf("unexpected initial order: first=%v last=%v", firstCard.key.wsID, lastCard.key.wsID)
	}

	// Drag bottom-most workspace (R2) to the left half of the first card (L1).
	from := image.Pt((lastCard.rect.Min.X+lastCard.rect.Max.X)/2, (lastCard.rect.Min.Y+lastCard.rect.Max.Y)/2)
	to := image.Pt(firstCard.rect.Min.X+4, (firstCard.rect.Min.Y+firstCard.rect.Max.Y)/2)
	if !w.pointerDown(localView, from, 1) {
		t.Fatal("expected pointerDown on bottom workspace to succeed")
	}
	w.pointerMove(localView, to)
	w.pointerUp(localView, to)

	// Re-draw sidebar and confirm R2 is now first, followed by L1, L2, R1.
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, image.Rect(0, 0, 260, 700), color.NRGBA{A: 255})
	gotOrder := []uuid.UUID{
		w.sidebarWorkspaceCards[0].key.wsID,
		w.sidebarWorkspaceCards[1].key.wsID,
		w.sidebarWorkspaceCards[2].key.wsID,
		w.sidebarWorkspaceCards[3].key.wsID,
	}
	wantOrder := []uuid.UUID{r2, l1, l2, r1}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Fatalf("expected order %v, got %v", wantOrder, gotOrder)
		}
	}

	// Dragging bottom-most workspace (now R1) into the gap between card 0 and card 1 should place it at index 1.
	card0 := w.sidebarWorkspaceCards[0].rect
	card1 := w.sidebarWorkspaceCards[1].rect
	card3 := w.sidebarWorkspaceCards[3].rect
	from2 := image.Pt((card3.Min.X+card3.Max.X)/2, (card3.Min.Y+card3.Max.Y)/2)
	gapPt := image.Pt((card0.Max.X+card1.Min.X)/2, (card0.Min.Y+card0.Max.Y)/2)
	w.pointerDown(localView, from2, 1)
	w.pointerMove(localView, gapPt)
	w.pointerUp(localView, gapPt)

	localView.hitRegions = nil
	w.drawSidebar(localView, nil, image.Rect(0, 0, 260, 700), color.NRGBA{A: 255})
	if w.sidebarWorkspaceCards[1].key.wsID != r1 {
		t.Fatalf("expected R1 at index 1 after gap drop, got %v", w.sidebarWorkspaceCards[1].key.wsID)
	}
}

func TestWorkspaceDropSlotMath(t *testing.T) {
	cards := []sidebarWorkspaceCardLayout{
		{rect: image.Rect(10, 50, 110, 100)},
		{rect: image.Rect(116, 50, 216, 100)},
		{rect: image.Rect(10, 106, 110, 156)},
		{rect: image.Rect(116, 106, 216, 156)},
	}
	grid := image.Rect(0, 50, 226, 156)

	// Above row 0 -> slot 0 (move bottom card 3 to index 0).
	slot, ok := workspaceDropSlot(cards, grid, image.Pt(60, 35), 2)
	if !ok || slot != 0 || workspaceMoveIndex(3, slot, 4) != 0 {
		t.Fatalf("above row 0: got slot=%d ok=%v final=%d", slot, ok, workspaceMoveIndex(3, slot, 4))
	}
	// Below last row -> slot 4 (move top card 0 to index 3).
	slot, ok = workspaceDropSlot(cards, grid, image.Pt(60, 170), 2)
	if !ok || slot != 4 || workspaceMoveIndex(0, slot, 4) != 3 {
		t.Fatalf("below last row: got slot=%d ok=%v final=%d", slot, ok, workspaceMoveIndex(0, slot, 4))
	}
	// Right half of card 1 -> slot 2 (move card 0 to index 1).
	slot, ok = workspaceDropSlot(cards, grid, image.Pt(200, 75), 2)
	if !ok || slot != 2 || workspaceMoveIndex(0, slot, 4) != 1 {
		t.Fatalf("right half of card 1: got slot=%d ok=%v final=%d", slot, ok, workspaceMoveIndex(0, slot, 4))
	}
}

func TestTerminalAcceptsIMEBlockedByModalsAndChatInput(t *testing.T) {
	cfg := goconfig.Default()
	c := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	w := &EbitengineWindow{scale: 1, views: map[*WorkspaceClient]*nativeView{}}

	if !w.terminalAcceptsIME(c) {
		t.Fatal("expected terminal to accept IME when no modal or sidebar input is focused")
	}
	w.view(c).rename = &nativeRename{kind: "workspace", id: uuid.New()}
	if w.terminalAcceptsIME(c) {
		t.Fatal("expected rename modal to block terminal IME")
	}
	w.view(c).rename = nil

	c.settings.visible = true
	if w.terminalAcceptsIME(c) {
		t.Fatal("expected settings modal to block terminal IME")
	}
	c.settings.visible = false

	c.remoteFormVisible = true
	if w.terminalAcceptsIME(c) {
		t.Fatal("expected remote form modal to block terminal IME")
	}
	c.remoteFormVisible = false

	w.chatInitialized = true
	w.chatVisible = true
	w.chatFocused = true
	if w.terminalAcceptsIME(c) {
		t.Fatal("expected focused chat sidebar input to block terminal IME")
	}
	w.chatFocused = false

	w.disconnectConfirm = &disconnectPrompt{ID: uuid.New(), Name: "box"}
	if w.terminalAcceptsIME(c) {
		t.Fatal("expected disconnect confirmation modal to block terminal IME")
	}
	w.disconnectConfirm = nil

	if !w.terminalAcceptsIME(c) {
		t.Fatal("expected terminal to accept IME again after closing modals")
	}
}

func TestWorkspaceDefaultCWDReadsFromServerStateAndConfiguredHostColors(t *testing.T) {
	cfg := goconfig.Default()
	cfg.Theme.SidebarWorkspaceLocalColor = "#112233"
	cfg.Theme.SidebarWorkspaceRemoteColor1 = "#445566"

	localID, remoteID := uuid.New(), uuid.New()
	hosts := []nativeHost{
		{entry: ConnectionEntry{ID: localID, Name: "Local", Kind: "local", Status: "connected"}},
		{entry: ConnectionEntry{ID: remoteID, Name: "r1", Kind: "remote", Status: "connected"}},
	}
	palette := buildHostPalette(hosts, cfg.Theme)
	if got := hostAccentColor(hosts[0].entry, palette, false, cfg.Theme); got != configColor("#112233", 0) {
		t.Fatalf("expected configured local color #112233, got %v", got)
	}
	if got := hostAccentColor(hosts[1].entry, palette, false, cfg.Theme); got != configColor("#445566", 0) {
		t.Fatalf("expected configured remote color #445566, got %v", got)
	}

	wsID := uuid.New()
	c := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	c.state.Workspaces = []gomodel.WorkspaceDump{{ID: wsID, Title: "proj", DefaultCWD: "/var/tmp/proj"}}
	if got := c.WorkspaceDefaultCWD(wsID); got != "/var/tmp/proj" {
		t.Fatalf("expected WorkspaceDefaultCWD to read server state DefaultCWD, got %q", got)
	}
	c.SetWorkspaceDefaultCWD(wsID, "")
	if got := c.WorkspaceDefaultCWD(wsID); got != "" {
		t.Fatalf("expected cleared WorkspaceDefaultCWD to return empty, got %q", got)
	}
}

func TestChatDefaultAgentSettingAndUnavailableProviderDisabled(t *testing.T) {
	cfg := goconfig.Default()
	if cfg.UI.ChatDefaultAgent != "pi" {
		t.Fatalf("expected default ChatDefaultAgent to be pi, got %q", cfg.UI.ChatDefaultAgent)
	}

	c := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	c.SetProviderAvailability(map[string]bool{
		"claude": true,
		"pi":     true,
		"codex":  false,
	})
	w := &EbitengineWindow{scale: 1, size: image.Pt(1000, 700), views: map[*WorkspaceClient]*nativeView{}}

	// Default provider should be Pi when Pi is available.
	if got := w.currentChatProviderFor(c); got != "pi" {
		t.Fatalf("expected default provider pi, got %q", got)
	}

	// Open provider dropdown: codex (index 2) must be disabled and unselectable.
	w.handleChatOption(c, "provider", image.Rect(620, 40, 700, 62))
	if w.chatMenu == nil || len(w.chatMenu.items) != 3 {
		t.Fatalf("expected 3 provider dropdown items, got %#v", w.chatMenu)
	}
	if w.chatMenu.items[0].disabled || w.chatMenu.items[1].disabled || !w.chatMenu.items[2].disabled {
		t.Fatalf("expected only codex disabled, got %#v", w.chatMenu.items)
	}
	w.handleChatMenuItemClick(c, "2") // codex (disabled)
	if w.currentChatProviderFor(c) != "pi" {
		t.Fatalf("expected disabled codex click to keep pi, got %q", w.currentChatProviderFor(c))
	}

	// Clicking available claude (index 0) switches to claude.
	w.handleChatOption(c, "provider", image.Rect(620, 40, 700, 62))
	w.handleChatMenuItemClick(c, "0")
	if w.currentChatProviderFor(c) != "claude" {
		t.Fatalf("expected switching to available claude, got %q", w.currentChatProviderFor(c))
	}

	// When configured default Pi is unavailable on the server, fall back to an available provider.
	c2 := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	c2.SetProviderAvailability(map[string]bool{
		"claude": true,
		"pi":     false,
		"codex":  false,
	})
	w2 := &EbitengineWindow{scale: 1, size: image.Pt(1000, 700), views: map[*WorkspaceClient]*nativeView{}}
	if got := w2.currentChatProviderFor(c2); got != "claude" {
		t.Fatalf("expected fallback to available claude when pi is missing, got %q", got)
	}
}

func TestWorkspaceNameForDirAvoidsUsernameOnSubdirAndHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no home dir available")
	}
	sub := filepath.Join(home, "tmp", "computer_use")
	if got := workspaceNameForDir(sub); got != "computer_use" {
		t.Fatalf("expected computer_use for %s, got %q", sub, got)
	}
	if got := workspaceNameForDir(home); got != "~" {
		t.Fatalf("expected ~ for home dir %s, got %q", home, got)
	}
}

func TestSidebar154MaxShareAndPinnedHeaders(t *testing.T) {
	// Direct unit check on strict 1:5:4 max-share caps:
	// 1. All 3 overflowing -> exact 1:5:4 split.
	allFull := allocateSidebarHeights(500, [3]int{200, 600, 600})
	if allFull != [3]int{50, 250, 200} {
		t.Fatalf("expected [50 250 200] for all-full 1:5:4, got %v", allFull)
	}
	// 2. Short Hosts & empty Agents -> Hosts shrinks to 28, Workspaces stays strictly capped at 50% (250).
	wsCapped := allocateSidebarHeights(500, [3]int{28, 400, 0})
	if wsCapped != [3]int{28, 250, 0} {
		t.Fatalf("expected [28 250 0] when Hosts short and Agents empty, got %v", wsCapped)
	}
	// 3. Short Workspaces -> Hosts capped at 10% (50), Workspaces shrinks to 100, Agents capped at 40% (200).
	strictCaps := allocateSidebarHeights(500, [3]int{200, 100, 400})
	if strictCaps != [3]int{50, 100, 200} {
		t.Fatalf("expected [50 100 200] strict caps, got %v", strictCaps)
	}

	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	localView := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	localModel := gomodel.New()
	for i := 0; i < 14; i++ {
		wsID := localModel.CreateWorkspace("ws")
		_, _, _ = localModel.CreateTab(wsID, "shell", true)
	}
	localView.state = localModel.Dump()
	localConn := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: localConn, Name: "Local", Kind: "local", Status: "connected"}, localView, nil, true); err != nil {
		t.Fatal(err)
	}
	// Add several remote hosts so Hosts also overflows its max share.
	for i := 0; i < 10; i++ {
		rv := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
		rm := gomodel.New()
		rm.CreateWorkspace("rws")
		rv.state = rm.Dump()
		if err := manager.AddConnection(ConnectionEntry{ID: uuid.New(), Name: "remote-host-name", Kind: "remote", Status: "connected"}, rv, nil, false); err != nil {
			t.Fatal(err)
		}
	}

	w := &EbitengineWindow{multi: manager, scale: 1, size: image.Pt(1000, 520), views: map[*WorkspaceClient]*nativeView{}}
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, image.Rect(0, 0, 260, 520), color.NRGBA{A: 255})

	v := w.view(localView)
	// Workspaces header is pinned above sidebarWorkspacesRect, so cards start at sidebarWorkspacesRect.Min.Y.
	if len(w.sidebarWorkspaceCards) == 0 || w.sidebarWorkspaceCards[0].rect.Min.Y != v.sidebarWorkspacesRect.Min.Y {
		t.Fatalf("expected first workspace card directly under pinned header at Y=%d, got %v", v.sidebarWorkspacesRect.Min.Y, w.sidebarWorkspaceCards[0].rect)
	}

	// Hosts and Workspaces both overflow at scroll=0 -> should emit down triangles.
	hasHostsDown, hasWSDown := false, false
	for _, h := range localView.hitRegions {
		if h.Kind == hitSidebarScrollDown && h.Label == "hosts" {
			hasHostsDown = true
		}
		if h.Kind == hitSidebarScrollDown && h.Label == "workspaces" {
			hasWSDown = true
		}
	}
	if !hasHostsDown || !hasWSDown {
		t.Fatalf("expected down scroll triangles for overflowing sections, got hosts=%v ws=%v", hasHostsDown, hasWSDown)
	}

	// Wheel over Workspaces scrolls only Workspaces, not Hosts.
	wsPt := image.Pt((v.sidebarWorkspacesRect.Min.X+v.sidebarWorkspacesRect.Max.X)/2, (v.sidebarWorkspacesRect.Min.Y+v.sidebarWorkspacesRect.Max.Y)/2)
	if !w.wheel(localView, wsPt, 0, 60) {
		t.Fatal("expected wheel over Workspaces to be handled")
	}
	if v.sidebarWorkspacesScroll == 0 || v.sidebarHostsScroll != 0 {
		t.Fatalf("expected independent workspace scroll, got ws=%d hosts=%d", v.sidebarWorkspacesScroll, v.sidebarHostsScroll)
	}

	// Re-draw after scrolling down -> Workspaces now emits up triangle while sidebarWorkspacesRect stays pinned.
	pinnedTop := v.sidebarWorkspacesRect.Min.Y
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, image.Rect(0, 0, 260, 520), color.NRGBA{A: 255})
	if v.sidebarWorkspacesRect.Min.Y != pinnedTop {
		t.Fatalf("expected pinned workspaces viewport top %d, got %d", pinnedTop, v.sidebarWorkspacesRect.Min.Y)
	}
	hasWSUp := false
	for _, h := range localView.hitRegions {
		if h.Kind == hitSidebarScrollUp && h.Label == "workspaces" {
			hasWSUp = true
		}
	}
	if !hasWSUp {
		t.Fatal("expected up scroll triangle for scrolled Workspaces section")
	}
}

func TestTabBarOverflowLeftRightTriangles(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	model := gomodel.New()
	wsID := model.CreateWorkspace("main")
	var firstTab uuid.UUID
	for i := 0; i < 12; i++ {
		tabID, _, _ := model.CreateTab(wsID, "very-long-tab-title", false)
		if i == 0 {
			firstTab = tabID
		}
	}
	_ = model.ActivateTab(firstTab)
	view.state = model.Dump()
	if err := manager.AddConnection(ConnectionEntry{ID: uuid.New(), Name: "Local", Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, fonts: newNativeFonts(cfg), scale: 1, size: image.Pt(640, 480), views: map[*WorkspaceClient]*nativeView{}}
	w.layout(view, nil)

	v := w.view(view)
	if !v.tabOverflowRight || v.tabOverflowLeft {
		t.Fatalf("expected right-only tab overflow at scroll=0, got left=%v right=%v", v.tabOverflowLeft, v.tabOverflowRight)
	}
	hasRightHit := false
	for _, h := range view.hitRegions {
		if h.Kind == hitTabScrollRight {
			hasRightHit = true
		}
	}
	if !hasRightHit {
		t.Fatal("expected hitTabScrollRight when tabs overflow right")
	}

	// Scroll right slightly so the first tab is partially clipped instead of hidden completely.
	v.tabScroll = 40
	w.layout(view, nil)
	if !v.tabOverflowLeft {
		t.Fatalf("expected left tab overflow after scrolling right, got left=%v right=%v", v.tabOverflowLeft, v.tabOverflowRight)
	}
	hasLeftHit := false
	firstTabVisible := false
	for _, h := range view.hitRegions {
		if h.Kind == hitTabScrollLeft {
			hasLeftHit = true
		}
		if h.Kind == hitTab && h.ID == firstTab {
			firstTabVisible = true
		}
	}
	if !hasLeftHit {
		t.Fatal("expected hitTabScrollLeft after scrolling right")
	}
	if !firstTabVisible {
		t.Fatal("expected partially scrolled first tab to remain clipped and visible rather than hidden")
	}
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func TestSidebarWorkspaceClickPreservesScrollAcrossHosts(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	localView := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	localModel := gomodel.New()
	for i := 0; i < 10; i++ {
		wsID := localModel.CreateWorkspace("local-ws")
		_, _, _ = localModel.CreateTab(wsID, "shell", true)
	}
	localView.state = localModel.Dump()
	localConn := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: localConn, Name: "Local", Kind: "local", Status: "connected"}, localView, nil, true); err != nil {
		t.Fatal(err)
	}

	remoteView := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	remoteModel := gomodel.New()
	var remoteWS uuid.UUID
	for i := 0; i < 10; i++ {
		wsID := remoteModel.CreateWorkspace("remote-ws")
		_, _, _ = remoteModel.CreateTab(wsID, "shell", true)
		if i == 0 {
			remoteWS = wsID
		}
	}
	remoteView.state = remoteModel.Dump()
	remoteConn := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: remoteConn, Name: "build-box", Kind: "remote", Status: "connected"}, remoteView, nil, false); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, scale: 1, size: image.Pt(1000, 420), views: map[*WorkspaceClient]*nativeView{}}
	sidebarRect := image.Rect(0, 0, 260, 420)
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, sidebarRect, color.NRGBA{A: 255})

	// Scroll down in the Workspaces list while Local is active.
	lv := w.view(localView)
	wsCenter := image.Pt((lv.sidebarWorkspacesRect.Min.X+lv.sidebarWorkspacesRect.Max.X)/2, (lv.sidebarWorkspacesRect.Min.Y+lv.sidebarWorkspacesRect.Max.Y)/2)
	if !w.wheel(localView, wsCenter, 0, 120) {
		t.Fatal("expected wheel over Workspaces to scroll")
	}
	scrolled := w.sidebarWorkspacesScroll
	if scrolled <= 0 {
		t.Fatalf("expected positive workspace scroll, got %d", scrolled)
	}

	// Re-draw at scrolled offset, then click a visible Remote workspace card.
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, sidebarRect, color.NRGBA{A: 255})
	var targetHit *automationHit
	for i := range localView.hitRegions {
		h := &localView.hitRegions[i]
		if h.Kind == hitWorkspace && h.ID == remoteWS && !h.Rect.Empty() {
			targetHit = h
			break
		}
	}
	if targetHit == nil {
		t.Fatal("expected visible remote workspace hit after scrolling")
	}
	clickPt := image.Pt((targetHit.Rect.Min.X+targetHit.Rect.Max.X)/2, (targetHit.Rect.Min.Y+targetHit.Rect.Max.Y)/2)
	w.pointerDown(localView, clickPt, 1)
	w.pointerUp(localView, clickPt)

	if manager.ActiveConnectionID() != remoteConn {
		t.Fatalf("expected active connection to switch to remoteConn %s, got %s", remoteConn, manager.ActiveConnectionID())
	}

	// Drawing the sidebar with the newly active remote connection must preserve the exact scroll offset.
	remoteView.hitRegions = nil
	w.drawSidebar(remoteView, nil, sidebarRect, color.NRGBA{A: 255})
	if w.sidebarWorkspacesScroll != scrolled {
		t.Fatalf("expected workspace scroll %d to stay unchanged across host switch click, got %d", scrolled, w.sidebarWorkspacesScroll)
	}
	if w.view(remoteView).sidebarWorkspacesScroll != scrolled {
		t.Fatalf("expected remote nativeView scroll %d to stay synced, got %d", scrolled, w.view(remoteView).sidebarWorkspacesScroll)
	}
}

func TestSidebarShortcutCycleFollowsActiveWorkspace(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	localView := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	localModel := gomodel.New()
	wsIDs := make([]uuid.UUID, 0, 16)
	for i := 0; i < 16; i++ {
		wsID := localModel.CreateWorkspace("ws")
		_, _, _ = localModel.CreateTab(wsID, "shell", true)
		wsIDs = append(wsIDs, wsID)
	}
	_ = localModel.ActivateWorkspace(wsIDs[0])
	localView.state = localModel.Dump()
	localConn := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: localConn, Name: "Local", Kind: "local", Status: "connected"}, localView, nil, true); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, scale: 1, size: image.Pt(1000, 380), views: map[*WorkspaceClient]*nativeView{}}
	sidebarRect := image.Rect(0, 0, 260, 380)
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, sidebarRect, color.NRGBA{A: 255})

	// Confirm the last workspace starts below the visible viewport.
	wsListRect := w.view(localView).sidebarWorkspacesRect
	lastIdx := len(wsIDs) - 1
	if w.sidebarWorkspaceCards[lastIdx].rect.Max.Y <= wsListRect.Max.Y {
		t.Fatalf("expected last workspace card to start below viewport: card=%v viewport=%v", w.sidebarWorkspaceCards[lastIdx].rect, wsListRect)
	}

	// Cycle backwards by 1 from workspace 0 -> wraps to last workspace (off-screen below).
	if !w.cycleWorkspaceAcrossHosts(-1) {
		t.Fatal("expected cycleWorkspaceAcrossHosts(-1) to succeed")
	}
	_ = localModel.ActivateWorkspace(wsIDs[lastIdx])
	localView.state = localModel.Dump()

	localView.hitRegions = nil
	w.drawSidebar(localView, nil, sidebarRect, color.NRGBA{A: 255})
	wsListRect = w.view(localView).sidebarWorkspacesRect
	if w.sidebarWorkspacesScroll <= 0 {
		t.Fatalf("expected shortcut switch to scroll down to reveal last workspace, got scroll=%d", w.sidebarWorkspacesScroll)
	}
	lastCard := w.sidebarWorkspaceCards[lastIdx].rect
	if lastCard.Min.Y < wsListRect.Min.Y || lastCard.Max.Y > wsListRect.Max.Y {
		t.Fatalf("expected last workspace card %v to be visible within %v", lastCard, wsListRect)
	}

	// Cycle forwards by 1 -> wraps back to workspace 0 (off-screen above).
	if !w.cycleWorkspaceAcrossHosts(1) {
		t.Fatal("expected cycleWorkspaceAcrossHosts(1) to succeed")
	}
	_ = localModel.ActivateWorkspace(wsIDs[0])
	localView.state = localModel.Dump()

	localView.hitRegions = nil
	w.drawSidebar(localView, nil, sidebarRect, color.NRGBA{A: 255})
	firstCard := w.sidebarWorkspaceCards[0].rect
	if firstCard.Min.Y < wsListRect.Min.Y || firstCard.Max.Y > wsListRect.Max.Y {
		t.Fatalf("expected first workspace card %v to be visible within %v after cycling back", firstCard, wsListRect)
	}
}

func TestSidebarAgentsAutoDockRestoreCollapseAndSashResize(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	localView := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	localModel := gomodel.New()
	wsID := localModel.CreateWorkspace("main")
	tabID, paneID, _ := localModel.CreateTab(wsID, "shell", true)
	localView.state = localModel.Dump()
	localConn := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: localConn, Name: "Local", Kind: "local", Status: "connected"}, localView, nil, true); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, scale: 1, size: image.Pt(1000, 560), views: map[*WorkspaceClient]*nativeView{}}
	sidebarRect := image.Rect(0, 0, 260, 560)

	findHit := func(kind automationHitKind) *automationHit {
		for i := range localView.hitRegions {
			if localView.hitRegions[i].Kind == kind {
				return &localView.hitRegions[i]
			}
		}
		return nil
	}

	// 1. With no agents, Agents header is NOT hidden — it is docked at the bottom, and no sash is shown.
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, sidebarRect, color.NRGBA{A: 255})
	agentsHdr := findHit(hitSidebarToggleAgents)
	if agentsHdr == nil {
		t.Fatal("expected Agents toggle header to remain visible when no agents exist")
	}
	if !w.sidebarAgentsCollapsed {
		t.Fatal("expected Agents section to be auto-docked (collapsed) when no agents exist")
	}
	if findHit(hitSidebarSectionResize) != nil {
		t.Fatal("expected no resize sash when Agents is collapsed")
	}
	wsRectDocked := w.view(localView).sidebarWorkspacesRect
	if agentsHdr.Rect.Min.Y <= wsRectDocked.Max.Y {
		t.Fatalf("expected docked Agents header (%v) below Workspaces (%v)", agentsHdr.Rect, wsRectDocked)
	}

	// 2. Clicking the docked Agents header manually expands it and shows the draggable sash.
	hdrPt := image.Pt((agentsHdr.Rect.Min.X+agentsHdr.Rect.Max.X)/2, (agentsHdr.Rect.Min.Y+agentsHdr.Rect.Max.Y)/2)
	w.pointerDown(localView, hdrPt, 1)
	w.pointerUp(localView, hdrPt)

	localView.hitRegions = nil
	w.drawSidebar(localView, nil, sidebarRect, color.NRGBA{A: 255})
	if w.sidebarAgentsCollapsed {
		t.Fatal("expected Agents section to expand after clicking its header")
	}
	sash := findHit(hitSidebarSectionResize)
	if sash == nil {
		t.Fatal("expected draggable sash when both Workspaces and Agents are expanded")
	}
	agentsRectBefore := w.view(localView).sidebarAgentsRect
	if agentsRectBefore.Empty() {
		t.Fatal("expected non-empty Agents viewport when expanded")
	}

	// 3. Drag the sash upward to give Agents a larger proportion.
	sashStart := image.Pt((sash.Rect.Min.X+sash.Rect.Max.X)/2, (sash.Rect.Min.Y+sash.Rect.Max.Y)/2)
	w.pointerDown(localView, sashStart, 1)
	w.pointerMove(localView, image.Pt(sashStart.X, sashStart.Y-60))
	w.pointerUp(localView, image.Pt(sashStart.X, sashStart.Y-60))
	draggedRatio := w.sidebarAgentsRatio
	if draggedRatio <= defaultSidebarAgentsRatio {
		t.Fatalf("expected dragging sash up to increase agents ratio above %.2f, got %.2f", defaultSidebarAgentsRatio, draggedRatio)
	}
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, sidebarRect, color.NRGBA{A: 255})
	if w.view(localView).sidebarAgentsRect.Dy() <= agentsRectBefore.Dy() {
		t.Fatalf("expected Agents viewport to grow after dragging sash up: before=%d after=%d", agentsRectBefore.Dy(), w.view(localView).sidebarAgentsRect.Dy())
	}

	// 4. Collapse Agents manually, then add an Agent -> auto-expands and restores draggedRatio.
	agentsHdr = findHit(hitSidebarToggleAgents)
	hdrPt = image.Pt((agentsHdr.Rect.Min.X+agentsHdr.Rect.Max.X)/2, (agentsHdr.Rect.Min.Y+agentsHdr.Rect.Max.Y)/2)
	w.pointerDown(localView, hdrPt, 1)
	w.pointerUp(localView, hdrPt)
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, sidebarRect, color.NRGBA{A: 255})
	if !w.sidebarAgentsCollapsed {
		t.Fatal("expected Agents to collapse after second header click")
	}

	// Now an agent appears.
	localView.state.StateRevision++
	localView.state.Agents = []any{
		map[string]any{
			"kind":         "pi",
			"label":        "Pi",
			"workspace_id": wsID,
			"tab_id":       tabID,
			"pane_id":      paneID,
			"terminal_id":  uuid.New(),
			"status":       "Running",
			"active":       true,
		},
	}
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, sidebarRect, color.NRGBA{A: 255})
	if w.sidebarAgentsCollapsed {
		t.Fatal("expected Agents to auto-restore when an agent appears")
	}
	if absInt(int((w.effectiveSidebarAgentsRatio()-draggedRatio)*1000)) > 1 {
		t.Fatalf("expected restored ratio %.3f to match dragged ratio %.3f", w.effectiveSidebarAgentsRatio(), draggedRatio)
	}

	// 5. Remove all agents -> auto-docks back to bottom.
	localView.state.StateRevision++
	localView.state.Agents = nil
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, sidebarRect, color.NRGBA{A: 255})
	if !w.sidebarAgentsCollapsed {
		t.Fatal("expected Agents to auto-dock at bottom when all agents exit")
	}

	// 6. Collapse Workspaces header -> Workspaces viewport becomes empty.
	wsHdr := findHit(hitSidebarToggleWorkspaces)
	if wsHdr == nil {
		t.Fatal("expected Workspaces toggle header")
	}
	wsHdrPt := image.Pt((wsHdr.Rect.Min.X+wsHdr.Rect.Max.X)/2, (wsHdr.Rect.Min.Y+wsHdr.Rect.Max.Y)/2)
	w.pointerDown(localView, wsHdrPt, 1)
	w.pointerUp(localView, wsHdrPt)
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, sidebarRect, color.NRGBA{A: 255})
	if !w.sidebarWorkspacesCollapsed || !w.view(localView).sidebarWorkspacesRect.Empty() {
		t.Fatalf("expected Workspaces to collapse with empty viewport, collapsed=%v rect=%v", w.sidebarWorkspacesCollapsed, w.view(localView).sidebarWorkspacesRect)
	}
}
