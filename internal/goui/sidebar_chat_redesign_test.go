package goui

import (
	"image"
	"image/color"
	"testing"

	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/SurTeam/Water/internal/govt"
	"github.com/google/uuid"
)

func TestSidebarHostFilterAllLocalRemoteAndTwoColGridFold(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	// Local connection with 5 workspaces.
	localView := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	localModel := gomodel.New()
	for i := 0; i < 5; i++ {
		wsID := localModel.CreateWorkspace("local-ws")
		_, _, _ = localModel.CreateTab(wsID, "shell", true)
	}
	localView.state = localModel.Dump()
	localConn := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: localConn, Name: "Local", Kind: "local", Status: "connected"}, localView, nil, true); err != nil {
		t.Fatal(err)
	}

	// Remote connection with 3 workspaces.
	remoteView := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	remoteModel := gomodel.New()
	for i := 0; i < 3; i++ {
		wsID := remoteModel.CreateWorkspace("remote-ws")
		_, _, _ = remoteModel.CreateTab(wsID, "shell", true)
	}
	remoteView.state = remoteModel.Dump()
	remoteConn := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: remoteConn, Name: "build-box", Kind: "remote", Status: "connected"}, remoteView, nil, false); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, scale: 1, views: map[*WorkspaceClient]*nativeView{}}

	// Default filter is All (uuid.Nil): 8 workspaces folded to 6 cards in 2 columns + toggle button.
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, image.Rect(0, 0, 260, 800), color.NRGBA{A: 255})
	var wsHits []automationHit
	var filterHits []automationHit
	var hasMoreToggle bool
	for _, h := range localView.hitRegions {
		switch h.Kind {
		case hitWorkspace:
			wsHits = append(wsHits, h)
		case hitSidebarHostFilter:
			filterHits = append(filterHits, h)
		case hitSidebarToggleWorkspaces:
			hasMoreToggle = true
		}
	}
	if len(filterHits) != 3 {
		t.Fatalf("expected 3 host filter pills (All, Local, build-box), got %d", len(filterHits))
	}
	if filterHits[0].ID != uuid.Nil {
		t.Fatalf("expected first host filter pill to be All (uuid.Nil), got %v", filterHits[0].ID)
	}
	if len(wsHits) != 6 || !hasMoreToggle {
		t.Fatalf("expected 6 folded workspace cards + more toggle, got %d cards, toggle=%v", len(wsHits), hasMoreToggle)
	}
	// Verify 2-column layout: card 0 and card 1 share the same Y row and card 1 is to the right of card 0.
	if wsHits[0].Rect.Min.Y != wsHits[1].Rect.Min.Y || wsHits[1].Rect.Min.X <= wsHits[0].Rect.Max.X {
		t.Fatalf("expected 2-column grid, got card0=%v card1=%v", wsHits[0].Rect, wsHits[1].Rect)
	}

	// Expanding shows all 8 workspaces (5 local + 3 remote).
	w.sidebarWorkspacesExpanded = true
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, image.Rect(0, 0, 260, 800), color.NRGBA{A: 255})
	localCount, remoteCount := 0, 0
	for _, h := range localView.hitRegions {
		if h.Kind == hitWorkspace {
			if h.Label == localConn.String() {
				localCount++
			} else if h.Label == remoteConn.String() {
				remoteCount++
			}
		}
	}
	if localCount != 5 || remoteCount != 3 {
		t.Fatalf("expected 5 local + 3 remote workspaces in All mode, got %d local + %d remote", localCount, remoteCount)
	}

	// Filtering to Remote shows only the 3 remote workspaces.
	w.sidebarHostFilter = remoteConn
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, image.Rect(0, 0, 260, 800), color.NRGBA{A: 255})
	wsHits = nil
	for _, h := range localView.hitRegions {
		if h.Kind == hitWorkspace {
			wsHits = append(wsHits, h)
		}
	}
	if len(wsHits) != 3 {
		t.Fatalf("expected 3 remote workspaces when filtered to remote, got %d", len(wsHits))
	}
	for _, h := range wsHits {
		if h.Label != remoteConn.String() {
			t.Fatalf("unexpected host in remote filter: %s", h.Label)
		}
	}
}

func TestSidebarAgentStatusGroupingOrder(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	model := gomodel.New()
	wsID := model.CreateWorkspace("main")

	addAgent := func(name string, oscState int) (uuid.UUID, uuid.UUID) {
		_, paneID, err := model.CreateTab(wsID, name, true)
		if err != nil {
			t.Fatal(err)
		}
		termID := uuid.New()
		if err := model.InstallTerminal(paneID, gomodel.TerminalMeta{TerminalID: termID, ProcessName: "zsh"}); err != nil {
			t.Fatal(err)
		}
		model.SetTerminalForeground(termID, "claude")
		emu := govt.New(80, 24, 10)
		t.Cleanup(func() { emu.Close() })
		if oscState >= 0 {
			emu.Write([]byte("\x1b]9;4;" + string(rune('0'+oscState)) + ";0\x07"))
		}
		view.terminals[termID] = &terminalClient{id: termID, emu: emu}
		return paneID, termID
	}

	idlePane, _ := addAgent("idle-agent", 0)    // Idle -> Other agents
	runPane, _ := addAgent("running-agent", 3)  // Running -> Working
	needPane, _ := addAgent("paused-agent", 4)  // Paused -> Needs you
	view.state = model.Dump()

	connID := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: connID, Name: "Local", Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, scale: 1, views: map[*WorkspaceClient]*nativeView{}}
	w.drawSidebar(view, nil, image.Rect(0, 0, 260, 800), color.NRGBA{A: 255})

	pos := map[uuid.UUID]int{}
	for _, h := range view.hitRegions {
		if h.Kind == hitAgent {
			pos[h.ID] = h.Rect.Min.Y
		}
	}
	if len(pos) != 3 {
		t.Fatalf("expected 3 agent hits, got %d", len(pos))
	}
	if !(pos[needPane] < pos[runPane] && pos[runPane] < pos[idlePane]) {
		t.Fatalf("expected Needs you (%d) < Working (%d) < Other (%d)", pos[needPane], pos[runPane], pos[idlePane])
	}
}

func TestRightChatPanelToggleSendAndMirror(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	model := gomodel.New()
	wsID := model.CreateWorkspace("main")
	_, paneID, err := model.CreateTab(wsID, "agent", true)
	if err != nil {
		t.Fatal(err)
	}
	termID := uuid.New()
	if err := model.InstallTerminal(paneID, gomodel.TerminalMeta{TerminalID: termID, ProcessName: "zsh"}); err != nil {
		t.Fatal(err)
	}
	view.state = model.Dump()

	connID := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: connID, Name: "Local", Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, scale: 1, views: map[*WorkspaceClient]*nativeView{}}
	if !w.isChatVisible() {
		t.Fatal("chat panel should be visible by default")
	}

	// Draw chat panel and verify hit regions exist.
	w.drawChatPanel(view, nil, image.Rect(600, 0, 920, 700), 36)
	var hasField, hasSend, hasToggle, hasClear, hasSync bool
	for _, h := range view.hitRegions {
		switch h.Kind {
		case hitChatField:
			hasField = true
		case hitChatSend:
			hasSend = true
		case hitChatToggle:
			hasToggle = true
		case hitChatClear:
			hasClear = true
		case hitChatSync:
			hasSync = true
		}
	}
	if !hasField || !hasSend || !hasToggle || !hasClear || !hasSync {
		t.Fatalf("missing chat panel hit regions: field=%v send=%v toggle=%v clear=%v sync=%v", hasField, hasSend, hasToggle, hasClear, hasSync)
	}

	// Blinking cursor should be active when chat composer is focused.
	w.chatFocused = true
	if !w.fieldCursorBlinks(view) {
		t.Fatal("expected fieldCursorBlinks=true when chat composer is focused")
	}

	// Sending a message records the user message and clears the editor.
	w.chatEditor.SetText("hello agent")
	w.sendChatMessage(view)
	if w.chatEditor.Text() != "" {
		t.Fatalf("expected chatEditor cleared after send, got %q", w.chatEditor.Text())
	}
	thread := w.chatThreadFor(paneID)
	if len(thread.messages) == 0 || thread.messages[0].role != "user" || thread.messages[0].text != "hello agent" {
		t.Fatalf("unexpected thread messages: %#v", thread.messages)
	}

	// diffTerminalLines extracts only the new terminal output after the prompt.
	got := diffTerminalLines([]string{"$ ready"}, []string{"$ ready", "hello agent", "Done! Fixed the issue."}, "hello agent")
	if got != "Done! Fixed the issue." {
		t.Fatalf("unexpected terminal diff: %q", got)
	}

	// Clear and toggle.
	w.clearChatThread(view)
	if _, ok := w.chatThreads[paneID]; ok {
		t.Fatal("expected chat thread cleared")
	}
	w.toggleChatPanel()
	if w.isChatVisible() || w.chatFocused {
		t.Fatal("expected chat panel hidden and unfocused after toggle")
	}
}
