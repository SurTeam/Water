package goui

import (
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestUnifiedTUISessionArgsAndTranscriptResults(t *testing.T) {
	tmp := t.TempDir()

	// 1. Claude TUI launch args (new --session-id vs existing --resume).
	cl := newProtocolSession("claude", tmp, nil)
	cl.sessionID = "11111111-1111-1111-1111-111111111111"
	cl.sessionPath = filepath.Join(tmp, "missing.jsonl")
	cl.applyOption("model")      // "" -> "sonnet"
	cl.applyOption("thinking")   // "" -> "low"
	cl.applyOption("permission") // "default" -> "plan"
	clArgs := strings.Join(cl.buildLaunchArgsLocked(), " ")
	for _, want := range []string{"--session-id 11111111-1111-1111-1111-111111111111", "--model sonnet", "--effort low", "--permission-mode plan"} {
		if !strings.Contains(clArgs, want) {
			t.Fatalf("claude TUI args missing %q: %s", want, clArgs)
		}
	}
	// When session file exists, switches cleanly to --resume.
	existingFile := filepath.Join(tmp, "existing.jsonl")
	_ = os.WriteFile(existingFile, []byte("{}\n"), 0o644)
	cl.sessionPath = existingFile
	if got := strings.Join(cl.buildLaunchArgsLocked(), " "); !strings.Contains(got, "--resume 11111111-1111-1111-1111-111111111111") {
		t.Fatalf("expected --resume for existing claude session, got %s", got)
	}

	// 2. Pi TUI launch args (--session, --model, --thinking).
	pi := newProtocolSession("pi", tmp, nil)
	pi.sessionPath = filepath.Join(tmp, "pi-s1.jsonl")
	pi.opts.model = "claude-sonnet-4-5"
	pi.opts.thinking = "high"
	piArgs := strings.Join(pi.buildLaunchArgsLocked(), " ")
	for _, want := range []string{"--session " + pi.sessionPath, "--model claude-sonnet-4-5", "--thinking high"} {
		if !strings.Contains(piArgs, want) {
			t.Fatalf("pi TUI args missing %q: %s", want, piArgs)
		}
	}

	// 3. Codex TUI launch args (new vs resume <id>).
	cx := newProtocolSession("codex", tmp, nil)
	cx.applyOption("model")    // "" -> "gpt-5.3-codex"
	cx.applyOption("thinking") // "" -> "low"
	cx.applyOption("sandbox")  // "workspace-write" -> "read-only"
	cxArgs := strings.Join(cx.buildLaunchArgsLocked(), " ")
	for _, want := range []string{"-m gpt-5.3-codex", "model_reasoning_effort=low", "-s read-only"} {
		if !strings.Contains(cxArgs, want) {
			t.Fatalf("codex TUI args missing %q: %s", want, cxArgs)
		}
	}
	cx.sessionID = "cx-thread-1"
	if got := strings.Join(cx.buildLaunchArgsLocked(), " "); !strings.Contains(got, "resume cx-thread-1") {
		t.Fatalf("expected codex resume <id>, got %s", got)
	}

	// 4. Transcript parser captures tool args + results for Claude, Pi, and Codex.
	claudeFile := filepath.Join(tmp, "cl.jsonl")
	_ = os.WriteFile(claudeFile, []byte(strings.Join([]string{
		`{"type":"user","timestamp":"2026-12-11T02:00:00Z","message":{"content":"Check git"}}`,
		`{"type":"assistant","timestamp":"2026-12-11T02:00:02Z","message":{"model":"claude-opus-4-5","content":[{"type":"tool_use","id":"u1","name":"Bash","input":{"command":"git status"}}]}}`,
		`{"type":"user","timestamp":"2026-12-11T02:00:03Z","message":{"content":[{"type":"tool_result","tool_use_id":"u1","content":"On branch main","is_error":false}]}}`,
		`{"type":"assistant","timestamp":"2026-12-11T02:00:05Z","message":{"model":"claude-opus-4-5","content":[{"type":"text","text":"Clean tree."}]}}`,
	}, "\n")+"\n"), 0o644)
	msgs, model := loadSessionHistoryMessages("claude", claudeFile)
	if model != "claude-opus-4-5" || len(msgs) != 3 || msgs[1].role != "tool" || len(msgs[1].tools) != 1 ||
		msgs[1].tools[0].summary != "git status" || msgs[1].tools[0].output != "On branch main" || msgs[2].text != "Clean tree." {
		t.Fatalf("unexpected claude history parse: model=%q msgs=%#v", model, msgs)
	}

	// 5. Pending user message deduplication.
	pending := []chatMessage{{role: "user", text: "Check git", timestamp: time.Now()}}
	if rem := deduplicatePendingUser(pending, msgs); len(rem) != 0 {
		t.Fatalf("expected pending user message deduplicated, got %#v", rem)
	}
}

func TestTUIScreenStateMachineClassifier(t *testing.T) {
	// Codex update prompt -> autoSkip.
	st := classifyTUIScreen("codex", "1. Update now\n2. Skip\n3. Skip until next version\nenter continue · esc skip", 0, false)
	if !st.autoSkip || st.ready || st.waiting != nil {
		t.Fatalf("expected codex update autoSkip, got %+v", st)
	}

	// Folder trust dialog -> waiting kind=trust (never auto-approved).
	st = classifyTUIScreen("claude", "Do you trust the contents of this project?\n> 1. Yes, I trust this folder\n2. No, exit\nenter to confirm", 0, false)
	if st.waiting == nil || st.waiting.kind != "trust" || len(st.waiting.choices) != 2 || st.waiting.choices[0].key != "\r" {
		t.Fatalf("expected trust waiting state with direct Enter, got %+v", st)
	}
	// Claude's Security guide defaults cursor to "❯ No, exit" above "Yes, I trust this folder".
	st = classifyTUIScreen("claude", "Security guide\n❯ No, exit\n  Yes, I trust this folder\nEnter to confirm · Esc to cancel", 0, false)
	if st.waiting == nil || st.waiting.kind != "trust" || st.waiting.choices[0].key != "\x1b[B\r" {
		t.Fatalf("expected trust waiting state with Down+Enter, got %+v", st)
	}

	// Approval prompt with numbered choices -> waiting kind=approval.
	st = classifyTUIScreen("claude", "Run bash command?\nDo you want to proceed?\n1. Allow once\n2. Allow always\n3. No", 0, false)
	if st.waiting == nil || st.waiting.kind != "approval" || len(st.waiting.choices) != 3 {
		t.Fatalf("expected approval waiting state with 3 choices, got %+v", st)
	}

	// Autocomplete menu ("tab Complete") must NOT be misclassified as waiting choice.
	st = classifyTUIScreen("claude", "❯ /mod\n1. /model\n↑/↓ Navigate · enter Confirm · tab Complete", 0, false)
	if st.waiting != nil {
		t.Fatalf("autocomplete popup should not trigger waiting state: %+v", st)
	}

	// Busy via footer or OSC 9;4 progress.
	st = classifyTUIScreen("claude", "Thinking...\nesc to interrupt", 0, false)
	if !st.busy || st.ready {
		t.Fatalf("expected busy state, got %+v", st)
	}
	st = classifyTUIScreen("pi", "working", 3, true)
	if !st.busy {
		t.Fatalf("expected busy via OSC 9;4, got %+v", st)
	}

	// Ready prompts + live model/effort extraction from boot screens.
	st = classifyTUIScreen("claude", "Claude Code v2.1\n○ low · /effort\n────────\n❯\n────────\nQwen3.8 27B Uncensored · zhemin-gpu | CTX 0/262k 0%", 0, false)
	if !st.ready || st.busy || st.waiting != nil || st.detectedModel != "Qwen3.8 27B Uncensored" || st.detectedThinking != "low" {
		t.Fatalf("expected claude ready with model/effort, got %+v", st)
	}
	st = classifyTUIScreen("codex", "OpenAI Codex\nmodel: gpt-5.3-codex high\n› Ask Codex anything", 0, false)
	if !st.ready || st.busy || st.waiting != nil || st.detectedModel != "gpt-5.3-codex" || st.detectedThinking != "high" {
		t.Fatalf("expected codex ready with model/effort, got %+v", st)
	}
	st = classifyTUIScreen("pi", "❯\nzhemin-gpu/Qwen3.8-27B-Uncensored (medium) · ░░░ 0%/256k", 0, false)
	if !st.ready || st.detectedModel != "zhemin-gpu/Qwen3.8-27B-Uncensored" || st.detectedThinking != "medium" {
		t.Fatalf("expected pi ready with model/effort, got %+v", st)
	}

	// Claude path encoding replaces underscores with dashes.
	if got := encodeDashPath("/Users/clearain/tmp/computer_use"); got != "-Users-clearain-tmp-computer-use" {
		t.Fatalf("encodeDashPath underscore mismatch: got %q", got)
	}

	// Pi chips do not contain removed compact button.
	for _, ch := range buildProviderOptionChips("pi", protocolSnapshot{}) {
		if ch.key == "compact" {
			t.Fatal("compact chip should be removed")
		}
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
