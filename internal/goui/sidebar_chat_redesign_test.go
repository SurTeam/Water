package goui

import (
	"image"
	"image/color"
	"strings"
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

	// Before + New or Resume, composer is disabled (no hitChatField / hitChatSend).
	w.drawChatPanel(view, nil, image.Rect(600, 0, 940, 700), 36)
	var hasField, hasSend, hasToggle, hasNew, hasClear bool
	tabHits, optionHits := 0, 0
	var provAnchor image.Rectangle
	for _, h := range view.hitRegions {
		switch h.Kind {
		case hitChatField:
			hasField = true
		case hitChatSend:
			hasSend = true
		case hitChatToggle:
			hasToggle = true
		case hitChatNewSession:
			hasNew = true
		case hitChatClear:
			hasClear = true
		case hitRightPanelTab:
			tabHits++
		case hitChatOption:
			optionHits++
			if h.Label == "provider" {
				provAnchor = h.Rect
			}
		}
	}
	if hasField || hasSend || !hasToggle || !hasNew || hasClear || tabHits != 3 || optionHits < 4 {
		t.Fatalf("expected disabled composer before + New: field=%v send=%v toggle=%v new=%v clear=%v tabs=%d opts=%d", hasField, hasSend, hasToggle, hasNew, hasClear, tabHits, optionHits)
	}

	// Clicking + New activates the session and enables/focuses the composer.
	w.startNewChatSession(view)
	view.hitRegions = nil
	w.drawChatPanel(view, nil, image.Rect(600, 0, 940, 700), 36)
	for _, h := range view.hitRegions {
		if h.Kind == hitChatField {
			hasField = true
		}
		if h.Kind == hitChatSend {
			hasSend = true
		}
	}
	if !hasField || !hasSend || !w.chatFocused {
		t.Fatalf("expected enabled and focused composer after + New: field=%v send=%v focused=%v", hasField, hasSend, w.chatFocused)
	}

	// Clicking provider opens dropdown menu with 3 providers; picking Pi switches provider.
	w.handleChatOption(view, "provider", provAnchor)
	if w.chatMenu == nil || len(w.chatMenu.items) != 3 {
		t.Fatalf("expected 3-item provider dropdown, got %#v", w.chatMenu)
	}
	w.handleChatMenuItemClick(view, "1") // Pi
	if w.currentChatProvider() != "pi" || w.chatMenu != nil {
		t.Fatalf("expected provider=pi and menu closed, got %q menu=%v", w.currentChatProvider(), w.chatMenu)
	}

	// Dropdown wheel scrolling scrolls the dropdown and does NOT leak to w.chatScroll.
	var manyItems []chatDropdownItem
	for i := 0; i < 25; i++ {
		manyItems = append(manyItems, chatDropdownItem{label: "item"})
	}
	w.chatMenu = &chatDropdownMenu{kind: "resume", anchor: image.Rect(610, 40, 700, 62), upward: false, items: manyItems}
	w.drawChatDropdownMenu(view, nil, image.Rect(600, 0, 940, 700), color.NRGBA{A: 255}, color.NRGBA{A: 255}, color.NRGBA{A: 255}, color.NRGBA{A: 255}, color.NRGBA{A: 255}, color.NRGBA{A: 255})
	w.chatScroll = 0
	w.wheel(view, w.chatMenu.rect.Min.Add(image.Pt(20, 20)), 0, 80)
	if w.chatMenu.scroll == 0 || w.chatScroll != 0 {
		t.Fatalf("expected wheel to scroll dropdown (%d) without leaking to chatScroll (%d)", w.chatMenu.scroll, w.chatScroll)
	}
	w.chatMenu = nil

	// Cursor blinking follows Terminal.CursorBlink setting.
	w.chatFocused = true
	view.config.Terminal.CursorBlink = true
	if !w.fieldCursorBlinks(view) {
		t.Fatal("expected fieldCursorBlinks=true when CursorBlink=true")
	}
	view.config.Terminal.CursorBlink = false
	if w.fieldCursorBlinks(view) {
		t.Fatal("expected fieldCursorBlinks=false when CursorBlink=false")
	}

	// Before setting workspace default CWD, Files tab shows guidance (no file list).
	paneDir := t.TempDir()
	_ = model.InstallTerminal(paneID, gomodel.TerminalMeta{TerminalID: termID, ProcessName: "zsh", CWD: paneDir})
	view.state = model.Dump()
	w.rightPanelTab = "files"
	view.hitRegions = nil
	w.drawChatPanel(view, nil, image.Rect(600, 0, 940, 700), 36)
	if w.rightFiles != nil {
		t.Fatal("expected Files tab not to list directory before workspace default CWD is set")
	}
	var setBtnFound bool
	for _, h := range view.hitRegions {
		if h.Kind == hitFileEntry && h.Label == "__set_default_pane__" {
			setBtnFound = true
		}
	}
	if !setBtnFound {
		t.Fatal("expected guidance button to set current pane folder as workspace default")
	}

	// Right-clicking a terminal pane opens context menu bound to that paneID.
	view.hitRegions = []automationHit{{Rect: image.Rect(10, 40, 500, 600), Kind: hitPane, ID: paneID}}
	if !w.tryOpenContextMenu(view, image.Pt(100, 100)) || w.contextMenu == nil || w.contextMenu.paneID != paneID {
		t.Fatalf("expected right-click context menu with paneID=%v, got %#v", paneID, w.contextMenu)
	}
	w.handleContextMenuAction(view, "set-default-cwd")
	if got := view.WorkspaceDefaultCWD(wsID); got != paneDir {
		t.Fatalf("expected workspace default CWD=%q, got %q", paneDir, got)
	}

	// Workspace default CWD applies to tab.new and clamps Files browser root.
	rootDir := t.TempDir()
	view.SetWorkspaceDefaultCWD(wsID, rootDir)
	tabCmd := view.creationCommand("tab.new")
	if tabCmd["cwd"] != rootDir {
		t.Fatalf("expected tab.new cwd=%q, got %v", rootDir, tabCmd["cwd"])
	}
	w.rightPanelTab = "files"
	w.drawChatPanel(view, nil, image.Rect(600, 0, 940, 700), 36)
	w.handleFileUpClick(view)
	if w.rightFiles == nil || w.rightFiles.currentDir != rootDir {
		t.Fatalf("expected Files browser clamped at rootDir=%q, got %v", rootDir, w.rightFiles)
	}
	w.rightPanelTab = "preview"
	w.drawChatPanel(view, nil, image.Rect(600, 0, 940, 700), 36)

	w.closeAllChatSessions()
	w.toggleChatPanel()
	if w.isChatVisible() || w.chatFocused {
		t.Fatal("expected chat panel hidden and unfocused after toggle")
	}
}

func TestNativeProtocolParsersClaudePiCodex(t *testing.T) {
	// 1. Pi RPC protocol stream with tool args/results and thinkingLevel.
	piSess := newProtocolSession("pi", "/tmp", nil)
	piSess.running = true
	for _, line := range []string{
		`{"id":"init-state","type":"response","command":"get_state","success":true,"data":{"sessionId":"pi-s1","thinkingLevel":"high","model":{"id":"gemini-4-neon"}}}`,
		`{"type":"tool_execution_start","toolCallId":"t1","toolName":"read","args":{"path":"main.go"}}`,
		`{"type":"tool_execution_end","toolCallId":"t1","toolName":"read","result":{"content":[{"type":"text","text":"package main"}]},"isError":false}`,
		`{"type":"tool_execution_start","toolCallId":"t2","toolName":"bash","args":{"command":"go test ./..."}}`,
		`{"type":"tool_execution_end","toolCallId":"t2","toolName":"bash","result":"ok","isError":false}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Hello "}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"from Pi!"}}`,
		`{"type":"agent_settled"}`,
	} {
		piSess.handlePiRPCLineLocked([]byte(line))
	}
	snap := piSess.snapshot()
	if snap.model != "gemini-4-neon" || snap.thinking != "high" || snap.sessionID != "pi-s1" || snap.lastError != "" || snap.running {
		t.Fatalf("pi state mismatch: %+v", snap)
	}
	if len(snap.messages) != 2 || snap.messages[0].role != "tool" || len(snap.messages[0].tools) != 2 ||
		snap.messages[0].tools[0].summary != "main.go" || snap.messages[0].tools[0].output != "package main" ||
		snap.messages[0].tools[1].summary != "go test ./..." || !snap.messages[0].tools[1].done ||
		snap.messages[1].text != "Hello from Pi!" {
		t.Fatalf("unexpected pi messages: %#v", snap.messages)
	}
	// Expand & collapse tool call row.
	piSess.toggleToolExpanded(0)
	if !piSess.snapshot().messages[0].expanded {
		t.Fatal("expected tool row expanded after toggle")
	}
	piSess.toggleToolExpanded(0)
	if piSess.snapshot().messages[0].expanded {
		t.Fatal("expected tool row collapsed after second toggle")
	}

	// 2. Claude Code stream-json protocol with tool_use + tool_result.
	claudeSess := newProtocolSession("claude", "/tmp", nil)
	claudeSess.running = true
	for _, line := range []string{
		`{"type":"system","subtype":"init","session_id":"cl-1","model":"claude-opus-4-5"}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Checking "}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"now."}}}`,
		`{"type":"assistant","message":{"model":"claude-opus-4-5","content":[{"type":"tool_use","id":"u1","name":"Bash","input":{"command":"git status"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"u1","content":"On branch main","is_error":false}]}}`,
		`{"type":"assistant","message":{"model":"claude-opus-4-5","content":[{"type":"text","text":"All green!"}]}}`,
		`{"type":"result","subtype":"success","session_id":"cl-1","is_error":false}`,
	} {
		claudeSess.handleClaudeStreamLineLocked([]byte(line))
	}
	snap = claudeSess.snapshot()
	if snap.model != "claude-opus-4-5" || snap.sessionID != "cl-1" || snap.lastError != "" || snap.running {
		t.Fatalf("claude state mismatch: %+v", snap)
	}
	if len(snap.messages) != 3 || snap.messages[0].text != "Checking now." || snap.messages[1].role != "tool" ||
		len(snap.messages[1].tools) != 1 || snap.messages[1].tools[0].summary != "git status" || snap.messages[1].tools[0].output != "On branch main" ||
		snap.messages[2].text != "All green!" {
		t.Fatalf("unexpected claude messages: %#v", snap.messages)
	}

	// 3. Codex exec --json protocol with command output.
	codexSess := newProtocolSession("codex", "/tmp", nil)
	codexSess.running = true
	for _, line := range []string{
		`{"type":"thread.started","thread_id":"cx-99"}`,
		`{"type":"item.started","item":{"id":"c1","type":"command_execution","command":"ls -la"}}`,
		`{"type":"item.completed","item":{"id":"c1","type":"command_execution","aggregated_output":"README.md","exit_code":0}}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"Patched 1 file."}}`,
		`{"type":"turn.completed"}`,
	} {
		codexSess.handleCodexExecLineLocked([]byte(line))
	}
	snap = codexSess.snapshot()
	if snap.sessionID != "cx-99" || snap.lastError != "" || snap.running {
		t.Fatalf("codex state mismatch: %+v", snap)
	}
	if len(snap.messages) != 2 || snap.messages[0].role != "tool" || len(snap.messages[0].tools) != 1 ||
		snap.messages[0].tools[0].summary != "ls -la" || snap.messages[0].tools[0].output != "README.md" ||
		snap.messages[1].text != "Patched 1 file." {
		t.Fatalf("unexpected codex messages: %#v", snap.messages)
	}

	// 4. Trailing newlines & whitespace-only deltas before tool calls do not leave blank gaps.
	trimSess := newProtocolSession("pi", "/tmp", nil)
	trimSess.running = true
	trimSess.appendAssistantDeltaLocked("\n\n")
	trimSess.appendAssistantDeltaLocked("挑几个演示一下：\n\n\n")
	trimSess.recordToolStartLocked("x1", "bash", "ls")
	trimSess.appendAssistantDeltaLocked("\n\n再试几个：\n\n")
	trimSess.recordToolStartLocked("x2", "ffgrep", "foo")
	trimSess.closeToolGroupLocked()
	snap = trimSess.snapshot()
	if len(snap.messages) != 4 || snap.messages[0].text != "挑几个演示一下：" || snap.messages[1].role != "tool" || snap.messages[2].text != "再试几个：" || snap.messages[3].role != "tool" {
		t.Fatalf("expected trimmed messages without blank gaps, got %#v", snap.messages)
	}
}

func TestPerAgentNativeProtocolOptionsAndArgs(t *testing.T) {
	// Claude unique options: model, effort, permission-mode, continue.
	cl := newProtocolSession("claude", "/tmp", nil)
	cl.applyOption("model")      // "" -> "sonnet"
	cl.applyOption("thinking")   // "" -> "low"
	cl.applyOption("permission") // "default" -> "plan"
	cl.applyOption("resume")     // false -> true
	clArgs := strings.Join(cl.buildLaunchArgsLocked(), " ")
	for _, want := range []string{"--model sonnet", "--effort low", "--permission-mode plan", "--continue"} {
		if !strings.Contains(clArgs, want) {
			t.Fatalf("claude launch args missing %q: %s", want, clArgs)
		}
	}
	clChips := buildProviderOptionChips("claude", cl.snapshot())
	if len(clChips) != 3 || clChips[2].key != "permission" || !strings.HasPrefix(clChips[2].label, "plan") {
		t.Fatalf("unexpected claude chips: %#v", clChips)
	}

	// Codex unique options: model, model_reasoning_effort, sandbox, resume --last.
	cx := newProtocolSession("codex", "/tmp", nil)
	cx.applyOption("model")    // "" -> "gpt-5.3-codex"
	cx.applyOption("thinking") // "" -> "low"
	cx.applyOption("sandbox")  // "workspace-write" -> "read-only"
	cxArgs := strings.Join(cx.buildLaunchArgsLocked(), " ")
	for _, want := range []string{"-m gpt-5.3-codex", "model_reasoning_effort=low", "-s read-only"} {
		if !strings.Contains(cxArgs, want) {
			t.Fatalf("codex launch args missing %q: %s", want, cxArgs)
		}
	}
	cx.applyOption("resume")
	cxResumeArgs := strings.Join(cx.buildLaunchArgsLocked(), " ")
	if !strings.Contains(cxResumeArgs, "exec resume --last --json") {
		t.Fatalf("codex resume args mismatch: %s", cxResumeArgs)
	}
	cxChips := buildProviderOptionChips("codex", cx.snapshot())
	if len(cxChips) != 3 || cxChips[2].key != "sandbox" || !strings.HasPrefix(cxChips[2].label, "read-only") {
		t.Fatalf("unexpected codex chips: %#v", cxChips)
	}

	// Pi unique options: compact + live model/thinking + --session resume.
	pi := newProtocolSession("pi", "/tmp", nil)
	pi.sessionPath = "/tmp/s1.jsonl"
	piArgs := strings.Join(pi.buildLaunchArgsLocked(), " ")
	if !strings.Contains(piArgs, "--mode rpc --session /tmp/s1.jsonl") {
		t.Fatalf("pi launch args mismatch: %s", piArgs)
	}
	piChips := buildProviderOptionChips("pi", pi.snapshot())
	if len(piChips) != 3 || piChips[2].key != "compact" {
		t.Fatalf("unexpected pi chips: %#v", piChips)
	}
}

func TestChatMarkdownParsing(t *testing.T) {
	src := "# Title\n\n**文件 / 代码**\n- `read` — 读文件\n- [Water](https://example.com) *italic*\n\n```go\nfmt.Println(\"hi\")\n```\n"
	blocks := parseMarkdownBlocks(src)
	if len(blocks) != 5 {
		t.Fatalf("expected 5 markdown blocks, got %d: %#v", len(blocks), blocks)
	}
	if blocks[0].kind != mdHeading || blocks[0].level != 1 || blocks[0].text != "Title" {
		t.Fatalf("unexpected heading block: %#v", blocks[0])
	}
	if blocks[1].kind != mdParagraph {
		t.Fatalf("unexpected paragraph block: %#v", blocks[1])
	}
	boldSpans := parseMarkdownSpans(blocks[1].text)
	if len(boldSpans) != 1 || boldSpans[0].kind != spanBold || boldSpans[0].text != "文件 / 代码" {
		t.Fatalf("unexpected bold spans: %#v", boldSpans)
	}
	if blocks[2].kind != mdBullet || blocks[2].marker != "•" {
		t.Fatalf("unexpected bullet block: %#v", blocks[2])
	}
	bulletSpans := parseMarkdownSpans(blocks[2].text)
	if len(bulletSpans) != 2 || bulletSpans[0].kind != spanCode || bulletSpans[0].text != "read" {
		t.Fatalf("unexpected inline code spans: %#v", bulletSpans)
	}
	if blocks[4].kind != mdCodeBlock || blocks[4].lang != "go" || len(blocks[4].lines) != 1 {
		t.Fatalf("unexpected code block: %#v", blocks[4])
	}
}
