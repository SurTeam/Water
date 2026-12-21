package goui

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/SurTeam/Water/internal/gopty"
	"github.com/SurTeam/Water/internal/govt"
	"github.com/google/uuid"
	"github.com/hajimehoshi/ebiten/v2"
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

	// Default filter is All (uuid.Nil): all 8 workspaces laid out in 2 columns inside the scrollable 40% section.
	localView.hitRegions = nil
	w.drawSidebar(localView, nil, image.Rect(0, 0, 260, 800), color.NRGBA{A: 255})
	var wsHits []automationHit
	var filterHits []automationHit
	for _, h := range localView.hitRegions {
		switch h.Kind {
		case hitWorkspace:
			wsHits = append(wsHits, h)
		case hitSidebarHostFilter:
			filterHits = append(filterHits, h)
		}
	}
	if len(filterHits) != 3 {
		t.Fatalf("expected 3 host filter pills (All, Local, build-box), got %d", len(filterHits))
	}
	if filterHits[0].ID != uuid.Nil {
		t.Fatalf("expected first host filter pill to be All (uuid.Nil), got %v", filterHits[0].ID)
	}
	if len(wsHits) != 8 {
		t.Fatalf("expected 8 workspace cards in scrollable grid, got %d cards", len(wsHits))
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
	if w.isChatVisible() {
		t.Fatal("chat panel should be hidden by default")
	}
	w.toggleChatPanel()
	if !w.isChatVisible() {
		t.Fatal("chat panel should be visible after toggle")
	}

	// Before setting workspace default CWD, Agent creation is gated (+ New / Resume disabled).
	w.drawChatPanel(view, nil, image.Rect(600, 0, 940, 700), 36)
	var hasSetDefault bool
	for _, h := range view.hitRegions {
		if h.Kind == hitChatNewSession {
			t.Fatal("expected + New to be disabled before workspace default CWD is set")
		}
		if h.Kind == hitChatSetDefaultCWD {
			hasSetDefault = true
		}
	}
	if !hasSetDefault {
		t.Fatal("expected Use current folder CTA when workspace default CWD is unset")
	}
	w.startNewChatSession(view)
	if w.chatSessionActive(view) {
		t.Fatal("startNewChatSession must not create a session before workspace default CWD is set")
	}

	// Once workspace default CWD is set, + New / Resume unlock; composer stays disabled until started.
	view.SetWorkspaceDefaultCWD(wsID, t.TempDir())
	view.hitRegions = nil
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
	view.SetWorkspaceDefaultCWD(wsID, "")
	paneDir := t.TempDir()
	_ = model.InstallTerminal(paneID, gomodel.TerminalMeta{TerminalID: termID, ProcessName: "zsh", CWD: paneDir})
	view.state = model.Dump()
	w.setRightPanelTab("files")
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
	w.setRightPanelTab("files")
	w.drawChatPanel(view, nil, image.Rect(600, 0, 940, 700), 36)
	w.handleFileUpClick(view)
	if w.rightFiles == nil || w.rightFiles.currentDir != rootDir {
		t.Fatalf("expected Files browser clamped at rootDir=%q, got %v", rootDir, w.rightFiles)
	}
	w.setRightPanelTab("preview")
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

func TestSidebarManagedAgentsPersistAcrossSwitches(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	model := gomodel.New()
	wsID := model.CreateWorkspace("proj")
	_, paneID, err := model.CreateTab(wsID, "shell", true)
	if err != nil {
		t.Fatal(err)
	}
	_ = model.InstallTerminal(paneID, gomodel.TerminalMeta{TerminalID: uuid.New(), ProcessName: "zsh"})
	view.state = model.Dump()
	view.SetWorkspaceDefaultCWD(wsID, t.TempDir())

	connID := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: connID, Name: "Local", Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, scale: 1, views: map[*WorkspaceClient]*nativeView{}}
	defer w.closeAllChatSessions()

	// Create first managed session (Claude).
	w.chatMu.Lock()
	s1 := w.createChatSessionLocked(wsID, "claude", view.WorkspaceDefaultCWD(wsID))
	s1.mu.Lock()
	s1.active = true
	s1.phase = tuiPhaseReady
	s1.mu.Unlock()
	w.chatMu.Unlock()

	// Switch provider to Pi and create a second managed session.
	w.selectChatProvider(view, "pi")
	w.chatMu.Lock()
	s2 := w.createChatSessionLocked(wsID, "pi", view.WorkspaceDefaultCWD(wsID))
	s2.mu.Lock()
	s2.active = true
	s2.phase = tuiPhaseRunning
	s2.mu.Unlock()
	w.chatMu.Unlock()

	// Switch provider to Codex (no session yet) — both Claude and Pi MUST remain persisted in sidebar!
	w.selectChatProvider(view, "codex")

	view.hitRegions = nil
	w.drawSidebar(view, nil, image.Rect(0, 0, 260, 720), color.NRGBA{A: 255})
	seen := map[uuid.UUID]bool{}
	for _, h := range view.hitRegions {
		if h.Kind == hitManagedAgent {
			seen[h.ID] = true
		}
	}
	if !seen[s1.id] || !seen[s2.id] {
		t.Fatalf("expected both managed agents persisted in sidebar, got %v (want %v and %v)", seen, s1.id, s2.id)
	}

	// Clicking the first managed agent switches the active agent back to s1.
	w.activateManagedAgent(s1.id)
	w.chatMu.Lock()
	active := w.activeChatSessionLocked(wsID)
	w.chatMu.Unlock()
	if active == nil || active.id != s1.id {
		t.Fatalf("expected active agent to switch back to s1 (%v), got %v", s1.id, active)
	}
}

func TestWorkspaceSpecialAgentTabToggleAndLayout(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	model := gomodel.New()
	wsID := model.CreateWorkspace("proj")
	_, paneID, err := model.CreateTab(wsID, "shell", true)
	if err != nil {
		t.Fatal(err)
	}
	_ = model.InstallTerminal(paneID, gomodel.TerminalMeta{TerminalID: uuid.New(), ProcessName: "zsh"})
	view.state = model.Dump()
	view.SetWorkspaceDefaultCWD(wsID, t.TempDir())

	connID := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: connID, Name: "Local", Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{
		multi: manager,
		scale: 1,
		size:  image.Pt(1200, 760),
		views: map[*WorkspaceClient]*nativeView{},
		fonts: newNativeFonts(cfg),
	}
	defer w.closeAllChatSessions()

	w.chatMu.Lock()
	sess := w.createChatSessionLocked(wsID, "claude", view.WorkspaceDefaultCWD(wsID))
	sess.mu.Lock()
	sess.active = true
	sess.phase = tuiPhaseReady
	sess.mu.Unlock()
	w.chatMu.Unlock()

	// Initially special tab is hidden.
	if w.activeAgentTabSession(view) != nil || len(w.visibleAgentTabs(wsID)) != 0 {
		t.Fatal("expected special Agent tab hidden initially")
	}

	// Toggle >_ shows and activates the special interactive Agent tab in the workspace.
	w.toggleAgentTerminalTab(view)
	if got := w.activeAgentTabSession(view); got == nil || got.id != sess.id {
		t.Fatalf("expected active special Agent tab %v, got %v", sess.id, got)
	}
	if w.chatFocused {
		t.Fatal("expected chat composer unfocused when activating interactive Agent tab")
	}

	// Layout renders the special Agent tab in the tab bar and mounts its interactive pane.
	w.layout(view, nil)
	var hasAgentTab, hasAgentTabClose, hasAgentPane bool
	for _, h := range view.hitRegions {
		switch h.Kind {
		case hitAgentTab:
			if h.ID == sess.id {
				hasAgentTab = true
			}
		case hitAgentTabClose:
			if h.ID == sess.id {
				hasAgentTabClose = true
			}
		case hitPane:
			if h.ID == sess.id && h.Label == "agent-pty" {
				hasAgentPane = true
			}
		}
	}
	if !hasAgentTab || !hasAgentTabClose || !hasAgentPane {
		t.Fatalf("expected special Agent tab + close + interactive pane in layout: tab=%v close=%v pane=%v", hasAgentTab, hasAgentTabClose, hasAgentPane)
	}

	// Verify selection + copy on the managed Agent terminalClient uses normalized absolute coordinates.
	emu := govt.New(40, 5, 100)
	defer emu.Close()
	emu.Write([]byte("hello world"))
	sess.mu.Lock()
	sess.emu = emu
	sess.mu.Unlock()
	tc := sess.ensureTermClient(cfg)
	tc.mu.Lock()
	tc.emu = emu
	tc.snapshot = emu.FrameSnapshot()
	tc.mu.Unlock()
	// Select right-to-left over "world" (cols 11 -> 6 on row 0) to verify normalization and (row, col) order.
	tc.input.OnSelectionBoundaryStart(11, 0, false)
	tc.input.OnSelectionEnd(6, 0)
	if !tc.selection.Absolute {
		t.Fatal("expected Absolute=true on managed Agent terminal selection")
	}
	if got := tc.input.OnCopy(); got != "world" {
		t.Fatalf("expected OnCopy to return %q, got %q", "world", got)
	}

	// Toggling >_ again hides the special tab and returns to normal workspace tabs.
	w.toggleAgentTerminalTab(view)
	if w.activeAgentTabSession(view) != nil || len(w.visibleAgentTabs(wsID)) != 0 {
		t.Fatal("expected special Agent tab hidden after second toggle")
	}
}

func TestTUIUserMessageRecognitionAndBidirectionalSync(t *testing.T) {
	// 1. Prompt extraction from TUI screen across providers.
	if got := extractTUIPromptText("claude", "Claude Code\n────────\n❯ fix the sidebar bug\n────────\nCTX 0/200k"); got != "fix the sidebar bug" {
		t.Fatalf("expected claude prompt extraction, got %q", got)
	}
	if got := extractTUIPromptText("codex", "OpenAI Codex\n› explain this function\nmodel: gpt-5.3-codex"); got != "explain this function" {
		t.Fatalf("expected codex prompt extraction, got %q", got)
	}
	if got := extractTUIPromptText("claude", "❯ Try \"refactor utils\""); got != "" {
		t.Fatalf("placeholder prompt should be ignored, got %q", got)
	}
	if got := extractTUIPromptText("claude", "❯ /model"); got != "" {
		t.Fatalf("slash command should be ignored, got %q", got)
	}
	if got := extractTUIPromptText("claude", "Security guide\n❯ No, exit\n  Yes, I trust this folder"); got != "" {
		t.Fatalf("dialog cursor should be ignored, got %q", got)
	}

	// 2. Typing in interactive TUI tab captures user message on Enter and syncs to Agent message feed.
	sess := newProtocolSession("claude", "/tmp", nil)
	sess.mu.Lock()
	sess.active = true
	sess.phase = tuiPhaseReady
	sess.mu.Unlock()

	sess.writeUserInputToTUI([]byte("hello from TUI"))
	sess.writeUserInputToTUI([]byte{0x7f, 0x7f, 0x7f}) // Backspace "TUI"
	sess.writeUserInputToTUI([]byte("terminal"))
	sess.writeUserInputToTUI([]byte("\r"))

	snap := sess.snapshot()
	if len(snap.messages) != 1 || snap.messages[0].role != "user" || snap.messages[0].text != "hello from terminal" {
		t.Fatalf("expected bidirectional user message in Agent feed, got %#v", snap.messages)
	}

	// 3. Transcript deduplication removes pending copy once JSONL catches up.
	deduped := deduplicatePendingUser(sess.pendingUser, []chatMessage{{role: "user", text: "hello from terminal"}})
	if len(deduped) != 0 {
		t.Fatalf("expected pending user message deduplicated against transcript, got %#v", deduped)
	}

	// 4. Pressing Enter while answering a trust/approval dialog does NOT record a user chat message.
	sess.mu.Lock()
	sess.pendingUser = nil
	sess.phase = tuiPhaseWaitingUser
	sess.waitingPrompt = &tuiWaitingPrompt{kind: "trust", summary: "Trust folder?"}
	sess.mu.Unlock()
	sess.writeUserInputToTUI([]byte("1\r"))
	if snap := sess.snapshot(); len(snap.messages) != 0 {
		t.Fatalf("expected no user message recorded during waiting dialog, got %#v", snap.messages)
	}
}

func TestManagedAgentExitAndAutoClose(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	model := gomodel.New()
	wsID := model.CreateWorkspace("proj")
	_, paneID, err := model.CreateTab(wsID, "shell", true)
	if err != nil {
		t.Fatal(err)
	}
	_ = model.InstallTerminal(paneID, gomodel.TerminalMeta{TerminalID: uuid.New(), ProcessName: "zsh"})
	view.state = model.Dump()
	view.SetWorkspaceDefaultCWD(wsID, t.TempDir())

	connID := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: connID, Name: "Local", Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, scale: 1, views: map[*WorkspaceClient]*nativeView{}}
	defer w.closeAllChatSessions()

	// 1. Create two managed agents; show special tab for s2; send /exit in composer -> s2 closes and falls back to s1.
	w.chatMu.Lock()
	s1 := w.createChatSessionLocked(wsID, "claude", view.WorkspaceDefaultCWD(wsID))
	s1.mu.Lock()
	s1.active = true
	s1.phase = tuiPhaseReady
	s1.mu.Unlock()
	s2 := w.createChatSessionLocked(wsID, "pi", view.WorkspaceDefaultCWD(wsID))
	s2.mu.Lock()
	s2.active = true
	s2.phase = tuiPhaseReady
	s2.mu.Unlock()
	w.chatMu.Unlock()

	w.toggleAgentTerminalTab(view)
	if got := w.activeAgentTabSession(view); got == nil || got.id != s2.id {
		t.Fatalf("expected s2 special tab active, got %v", got)
	}

	w.chatEditor.SetText("/exit")
	w.sendChatMessage(view)

	if w.activeAgentTabSession(view) != nil || len(w.visibleAgentTabs(wsID)) != 0 {
		t.Fatal("expected s2 special tab closed after /exit")
	}
	w.chatMu.Lock()
	_, s2StillPresent := w.chatSessions[s2.id]
	activeAfter := w.activeChatSessionLocked(wsID)
	w.chatMu.Unlock()
	if s2StillPresent {
		t.Fatal("expected s2 removed from chatSessions after /exit")
	}
	if activeAfter == nil || activeAfter.id != s1.id {
		t.Fatalf("expected active agent to fall back to s1 (%v), got %v", s1.id, activeAfter)
	}

	// 2. Typing /exit in interactive TUI sets exitRequested without recording a chat message.
	s1.writeUserInputToTUI([]byte("/exit\r"))
	s1.mu.Lock()
	exitReq := s1.exitRequested
	s1.mu.Unlock()
	if !exitReq {
		t.Fatal("expected exitRequested=true after typing /exit in TUI")
	}
	if snap := s1.snapshot(); len(snap.messages) != 0 {
		t.Fatalf("expected /exit in TUI not recorded as user chat message, got %#v", snap.messages)
	}

	// 3. Real PTY clean exit (exit 0) triggers readPTYLoop -> onExit -> automatic close & sidebar removal.
	w.chatMu.Lock()
	s3 := w.createChatSessionLocked(wsID, "codex", view.WorkspaceDefaultCWD(wsID))
	s3.mu.Lock()
	s3.active = true
	s3.tabVisible = true
	s3.mu.Unlock()
	w.workspaceActiveAgentTab[wsID] = s3.id
	w.chatMu.Unlock()

	ptyOK, err := gopty.Start(exec.Command("sh", "-c", "exit 0"), &gopty.Size{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start clean-exit PTY: %v", err)
	}
	emuOK := govt.New(80, 24, 100)
	s3.mu.Lock()
	s3.ptySess = ptyOK
	s3.emu = emuOK
	s3.mu.Unlock()
	s3.readPTYLoop(ptyOK, emuOK)

	w.chatMu.Lock()
	_, s3StillPresent := w.chatSessions[s3.id]
	w.chatMu.Unlock()
	if s3StillPresent || w.activeAgentTabSession(view) != nil {
		t.Fatalf("expected clean PTY exit (0) to auto-close s3 and clear special tab: present=%v", s3StillPresent)
	}

	// 4. Unexpected non-zero PTY exit preserves error for diagnostics until user sends /exit.
	w.chatMu.Lock()
	s4 := w.createChatSessionLocked(wsID, "codex", view.WorkspaceDefaultCWD(wsID))
	s4.mu.Lock()
	s4.active = true
	s4.mu.Unlock()
	w.chatMu.Unlock()

	ptyFail, err := gopty.Start(exec.Command("sh", "-c", "exit 1"), &gopty.Size{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start failing PTY: %v", err)
	}
	emuFail := govt.New(80, 24, 100)
	s4.mu.Lock()
	s4.ptySess = ptyFail
	s4.emu = emuFail
	s4.mu.Unlock()
	s4.readPTYLoop(ptyFail, emuFail)

	w.chatMu.Lock()
	_, s4StillPresent := w.chatSessions[s4.id]
	w.chatMu.Unlock()
	if !s4StillPresent || s4.snapshot().lastError == "" {
		t.Fatalf("expected unexpected non-zero exit to stay visible with lastError: present=%v err=%q", s4StillPresent, s4.snapshot().lastError)
	}
	// User can still close the errored session with /exit.
	w.chatEditor.SetText("/exit")
	w.sendChatMessage(view)
	w.chatMu.Lock()
	_, s4StillPresent = w.chatSessions[s4.id]
	w.chatMu.Unlock()
	if s4StillPresent {
		t.Fatal("expected /exit to close previously errored session")
	}
}

func TestRightPanelPerWorkspaceVisibilityPersistence(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	model := gomodel.New()
	wsA := model.CreateWorkspace("ws-a")
	_, _, _ = model.CreateTab(wsA, "shell", true)
	wsB := model.CreateWorkspace("ws-b")
	_, _, _ = model.CreateTab(wsB, "shell", true)
	_ = model.ActivateWorkspace(wsA)
	view.state = model.Dump()

	connID := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: connID, Name: "Local", Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, scale: 1, views: map[*WorkspaceClient]*nativeView{}}
	// Both workspaces default to hidden.
	if w.isChatVisible() {
		t.Fatal("expected wsA right panel hidden by default")
	}
	// Expand right panel on wsA.
	w.toggleChatPanel()
	if !w.isChatVisible() {
		t.Fatal("expected wsA right panel visible after toggle")
	}
	// Switch to wsB -> must remain hidden.
	_ = model.ActivateWorkspace(wsB)
	view.state = model.Dump()
	if w.isChatVisible() {
		t.Fatal("expected wsB right panel to remain hidden when never expanded")
	}
	// Switch back to wsA -> must restore visible.
	_ = model.ActivateWorkspace(wsA)
	view.state = model.Dump()
	if !w.isChatVisible() {
		t.Fatal("expected wsA right panel to restore visible on switch back")
	}
	// Hide wsA, expand wsB, and verify independent restoration.
	w.toggleChatPanel()
	if w.isChatVisible() {
		t.Fatal("expected wsA right panel hidden after second toggle")
	}
	_ = model.ActivateWorkspace(wsB)
	view.state = model.Dump()
	w.toggleChatPanel()
	if !w.isChatVisible() {
		t.Fatal("expected wsB right panel visible after toggle")
	}
	_ = model.ActivateWorkspace(wsA)
	view.state = model.Dump()
	if w.isChatVisible() {
		t.Fatal("expected wsA right panel to stay hidden")
	}
	_ = model.ActivateWorkspace(wsB)
	view.state = model.Dump()
	if !w.isChatVisible() {
		t.Fatal("expected wsB right panel to restore visible")
	}
}

func writeTestPNG(t *testing.T, path string, width, height int, fill color.NRGBA) {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetNRGBA(x, y, fill)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
}

func writeMinimalValidPDF(t *testing.T, path string) {
	t.Helper()
	// Minimal valid single-page PDF 1.4 document.
	const pdf = "%PDF-1.4\n" +
		"1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\n" +
		"2 0 obj << /Type /Pages /Kids [3 0 R] /Count 1 >> endobj\n" +
		"3 0 obj << /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] >> endobj\n" +
		"xref\n0 4\n0000000000 65535 f \n0000000009 00000 n \n0000000058 00000 n \n0000000115 00000 n \n" +
		"trailer << /Size 4 /Root 1 0 R >>\nstartxref\n190\n%%EOF\n"
	if err := os.WriteFile(path, []byte(pdf), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRightPanelImagePDFPreviewAndAutoReload(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	model := gomodel.New()
	wsID := model.CreateWorkspace("proj")
	_, paneID, err := model.CreateTab(wsID, "shell", true)
	if err != nil {
		t.Fatal(err)
	}
	_ = model.InstallTerminal(paneID, gomodel.TerminalMeta{TerminalID: uuid.New(), ProcessName: "zsh"})
	view.state = model.Dump()

	rootDir := t.TempDir()
	view.SetWorkspaceDefaultCWD(wsID, rootDir)

	connID := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: connID, Name: "Local", Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, scale: 1, views: map[*WorkspaceClient]*nativeView{}}
	defer w.closeAllChatSessions()

	// 1. PNG and JPEG image decoding & proportional layout.
	pngPath := filepath.Join(rootDir, "chart.png")
	writeTestPNG(t, pngPath, 600, 300, color.NRGBA{R: 40, G: 120, B: 220, A: 255})
	jpgPath := filepath.Join(rootDir, "photo.jpg")
	{
		img := image.NewNRGBA(image.Rect(0, 0, 200, 100))
		f, err := os.Create(jpgPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := jpeg.Encode(f, img, nil); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()
	}

	st := w.ensureRightFiles(rootDir)
	st.openPreview(pngPath)
	st.mu.Lock()
	kind := st.previewKind
	pageCount := len(st.previewPages)
	bounds := image.Rectangle{}
	if pageCount > 0 {
		bounds = st.previewPages[0].Bounds()
	}
	meta := st.previewMeta
	st.mu.Unlock()
	if kind != previewKindImage || pageCount != 1 || bounds.Dx() != 600 || bounds.Dy() != 300 || !strings.Contains(meta, "600×300") {
		t.Fatalf("unexpected PNG preview state: kind=%v pages=%d bounds=%v meta=%q", kind, pageCount, bounds, meta)
	}
	// Headless draw computes scaled content height (availW=320 -> 600x300 scales to 320x160).
	w.drawRightPreviewTab(view, nil, image.Rect(600, 36, 940, 700), color.NRGBA{A: 255}, color.NRGBA{A: 255}, color.NRGBA{A: 255}, color.NRGBA{A: 255}, color.NRGBA{A: 255}, color.NRGBA{A: 255})
	if st.previewContentHeight <= 160 {
		t.Fatalf("expected scaled image previewContentHeight > 160, got %d", st.previewContentHeight)
	}

	st.openPreview(jpgPath)
	st.mu.Lock()
	jpgKind, jpgPages := st.previewKind, len(st.previewPages)
	st.mu.Unlock()
	if jpgKind != previewKindImage || jpgPages != 1 {
		t.Fatalf("expected JPEG preview decoded, got kind=%v pages=%d", jpgKind, jpgPages)
	}

	// 2. Auto-reload on image overwrite (e.g. terminal re-renders chart.png with new dimensions).
	st.openPreview(pngPath)
	st.previewScroll = 25
	writeTestPNG(t, pngPath, 300, 150, color.NRGBA{R: 220, G: 60, B: 60, A: 255})
	reloaded := false
	if !st.checkForUpdates(func() { reloaded = true }) || !reloaded {
		t.Fatal("expected checkForUpdates to detect modified PNG and invoke onReload")
	}
	st.mu.Lock()
	newBounds := st.previewPages[0].Bounds()
	st.mu.Unlock()
	if newBounds.Dx() != 300 || newBounds.Dy() != 150 {
		t.Fatalf("expected reloaded PNG dimensions 300x150, got %v", newBounds)
	}
	if st.previewScroll != 25 {
		t.Fatalf("expected previewScroll preserved on same-file reload, got %d", st.previewScroll)
	}

	// 3. Auto-reload on text file update and new directory artifact creation.
	txtPath := filepath.Join(rootDir, "output.txt")
	if err := os.WriteFile(txtPath, []byte("build v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st.reloadEntries()
	st.openPreview(txtPath)
	st.previewScroll = 18
	if err := os.WriteFile(txtPath, []byte("build v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	newArtifact := filepath.Join(rootDir, "fresh-artifact.txt")
	if err := os.WriteFile(newArtifact, []byte("compiled!\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !st.checkForUpdates(nil) {
		t.Fatal("expected checkForUpdates to detect updated text file and new directory artifact")
	}
	st.mu.Lock()
	gotTxt := st.previewContent
	foundArtifact := false
	for _, e := range st.entries {
		if e.name == "fresh-artifact.txt" {
			foundArtifact = true
			break
		}
	}
	st.mu.Unlock()
	if gotTxt != "build v2\n" || st.previewScroll != 18 || !foundArtifact {
		t.Fatalf("expected text reload + scroll preserved + new dir entry: txt=%q scroll=%d found=%v", gotTxt, st.previewScroll, foundArtifact)
	}

	// 4. PDF preview: multi-page rendering + real host PDF rendering + missing-backend fallback.
	pdfPath := filepath.Join(rootDir, "paper.pdf")
	writeMinimalValidPDF(t, pdfPath)

	// 4a. Multi-page injected renderer verifies async load, metadata, and stacked layout.
	done := make(chan struct{}, 2)
	st.mu.Lock()
	st.pdfRenderer = func(ctx context.Context, path string, maxPages int) ([]image.Image, error) {
		return []image.Image{
			image.NewNRGBA(image.Rect(0, 0, 400, 500)),
			image.NewNRGBA(image.Rect(0, 0, 400, 500)),
		}, nil
	}
	st.mu.Unlock()
	st.openPreviewWithNotify(pdfPath, func() {
		select {
		case done <- struct{}{}:
		default:
		}
	})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st.mu.Lock()
		ready := !st.previewLoading && st.previewKind == previewKindPDF && len(st.previewPages) == 2
		st.mu.Unlock()
		if ready {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	st.mu.Lock()
	pdfKind, pdfPages, pdfMeta := st.previewKind, len(st.previewPages), st.previewMeta
	st.mu.Unlock()
	if pdfKind != previewKindPDF || pdfPages != 2 || !strings.HasPrefix(pdfMeta, "2p ·") {
		t.Fatalf("expected 2-page PDF preview, got kind=%v pages=%d meta=%q", pdfKind, pdfPages, pdfMeta)
	}
	w.drawRightPreviewTab(view, nil, image.Rect(600, 36, 940, 700), color.NRGBA{A: 255}, color.NRGBA{A: 255}, color.NRGBA{A: 255}, color.NRGBA{A: 255}, color.NRGBA{A: 255}, color.NRGBA{A: 255})
	if st.previewContentHeight < 600 {
		t.Fatalf("expected 2-page PDF previewContentHeight >= 600, got %d", st.previewContentHeight)
	}

	// 4b. Graceful fallback when no PDF renderer is available.
	st.mu.Lock()
	st.pdfRenderer = func(ctx context.Context, path string, maxPages int) ([]image.Image, error) {
		return nil, fmt.Errorf("PDF renderer unavailable (install pdftoppm, mutool, or gs)")
	}
	st.mu.Unlock()
	st.openPreview(pdfPath)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st.mu.Lock()
		doneErr := !st.previewLoading && st.previewKind == previewKindError
		st.mu.Unlock()
		if doneErr {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	st.mu.Lock()
	errKind, errMsg := st.previewKind, st.previewError
	st.mu.Unlock()
	if errKind != previewKindError || !strings.Contains(errMsg, "PDF renderer unavailable") {
		t.Fatalf("expected graceful PDF fallback error, got kind=%v err=%q", errKind, errMsg)
	}

	// 4c. Real defaultRenderPDFPages on host when a backend is installed.
	if pages, err := defaultRenderPDFPages(context.Background(), pdfPath, 4); err == nil {
		if len(pages) < 1 {
			t.Fatal("expected at least 1 rendered page from defaultRenderPDFPages")
		}
	}

	// 5. Concurrent tab switching + preview file updates while watchRightFilesLoop is active.
	w.setChatVisibleForWorkspace(wsID, true)
	w.setRightPanelTab("preview")
	st.openPreview(txtPath)
	doneConc := make(chan struct{})
	go func() {
		defer close(doneConc)
		for i := 0; i < 40; i++ {
			switch i % 3 {
			case 0:
				w.setRightPanelTab("agent")
			case 1:
				w.setRightPanelTab("files")
			default:
				w.setRightPanelTab("preview")
			}
			_ = w.currentRightPanelTab()
			time.Sleep(5 * time.Millisecond)
		}
	}()
	for i := 0; i < 6; i++ {
		_ = os.WriteFile(txtPath, []byte(fmt.Sprintf("build iter %d\n", i)), 0o644)
		st.checkForUpdates(nil)
		time.Sleep(15 * time.Millisecond)
	}
	<-doneConc
}

func TestPreviewZoomPanReloadAndRightHeaderDrag(t *testing.T) {
	cfg := goconfig.Default()
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	model := gomodel.New()
	wsID := model.CreateWorkspace("proj")
	_, paneID, err := model.CreateTab(wsID, "shell", true)
	if err != nil {
		t.Fatal(err)
	}
	_ = model.InstallTerminal(paneID, gomodel.TerminalMeta{TerminalID: uuid.New(), ProcessName: "zsh"})
	view.state = model.Dump()

	rootDir := t.TempDir()
	view.SetWorkspaceDefaultCWD(wsID, rootDir)

	connID := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: connID, Name: "Local", Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, scale: 1, views: map[*WorkspaceClient]*nativeView{}}
	defer w.closeAllChatSessions()

	w.setChatVisibleForWorkspace(wsID, true)
	w.setRightPanelTab("preview")

	pngPath := filepath.Join(rootDir, "diagram.png")
	otherPath := filepath.Join(rootDir, "other.png")
	writeTestPNG(t, pngPath, 600, 400, color.NRGBA{R: 30, G: 100, B: 200, A: 255})
	writeTestPNG(t, otherPath, 200, 200, color.NRGBA{R: 80, G: 180, B: 90, A: 255})

	st := w.ensureRightFiles(rootDir)
	st.openPreview(pngPath)

	// Initial layout at 100% zoom.
	view.hitRegions = nil
	w.drawChatPanel(view, nil, image.Rect(600, 0, 940, 700), 36)
	baseH := st.previewContentHeight

	// 1. Right panel header emits hitTitlebar behind tabs and close button.
	// Check an empty point between the Preview tab pill and the close button (x=860, y=18).
	emptyHeaderPt := image.Pt(860, 18)
	var topAtEmpty automationHitKind
	var hasTabHit, hasCloseHit bool
	for i := len(view.hitRegions) - 1; i >= 0; i-- {
		h := view.hitRegions[i]
		if emptyHeaderPt.In(h.Rect) && topAtEmpty == 0 {
			topAtEmpty = h.Kind
		}
		if h.Kind == hitRightPanelTab {
			hasTabHit = true
		}
		if h.Kind == hitChatToggle {
			hasCloseHit = true
		}
	}
	if topAtEmpty != hitTitlebar || !hasTabHit || !hasCloseHit {
		t.Fatalf("expected right panel empty header to hit hitTitlebar (got %v) while keeping tabs=%v close=%v", topAtEmpty, hasTabHit, hasCloseHit)
	}

	// 2. Trackpad pinch queue + anchored zoom scales content and shows zoom reset badge.
	anchor := image.Pt(770, 220)
	w.enqueuePinch(0.69314718, anchor) // exp(ln(2)) = 2.0x
	if !w.drainPinchEvents() {
		t.Fatal("expected drainPinchEvents to apply queued pinch zoom")
	}
	st.mu.Lock()
	zoomAfterPinch := st.previewZoom
	scrollYAfterPinch := st.previewScroll
	scrollXAfterPinch := st.previewScrollX
	st.mu.Unlock()
	if zoomAfterPinch < 1.9 || zoomAfterPinch > 2.1 {
		t.Fatalf("expected ~2.0x zoom after pinch, got %v", zoomAfterPinch)
	}
	if scrollYAfterPinch <= 0 || scrollXAfterPinch <= 0 {
		t.Fatalf("expected anchored zoom to advance scrollX/scrollY, got x=%d y=%d", scrollXAfterPinch, scrollYAfterPinch)
	}

	view.hitRegions = nil
	w.drawChatPanel(view, nil, image.Rect(600, 0, 940, 700), 36)
	if st.previewContentHeight <= baseH || st.previewContentWidth <= 340 {
		t.Fatalf("expected zoomed content dimensions > base (baseH=%d, h=%d, w=%d)", baseH, st.previewContentHeight, st.previewContentWidth)
	}
	var hasZoomReset bool
	for _, h := range view.hitRegions {
		if h.Kind == hitPreviewZoomReset {
			hasZoomReset = true
			break
		}
	}
	if !hasZoomReset {
		t.Fatal("expected zoom reset badge hit region when zoomed != 100%")
	}

	// 3. Auto-reload of the same file preserves zoom scale and scrollX/scrollY position.
	st.mu.Lock()
	st.previewScroll = 55
	st.previewScrollX = 77
	st.mu.Unlock()
	writeTestPNG(t, pngPath, 600, 400, color.NRGBA{R: 200, G: 50, B: 50, A: 255})
	if !st.checkForUpdates(nil) {
		t.Fatal("expected checkForUpdates to reload updated diagram.png")
	}
	st.mu.Lock()
	zReload, syReload, sxReload := st.previewZoom, st.previewScroll, st.previewScrollX
	st.mu.Unlock()
	if zReload != zoomAfterPinch || syReload != 55 || sxReload != 77 {
		t.Fatalf("expected reload to preserve zoom/scroll (want z=%v y=55 x=77, got z=%v y=%d x=%d)", zoomAfterPinch, zReload, syReload, sxReload)
	}

	// 4. Reset zoom returns to 1.0 and scrollX=0; opening another file also resets zoom.
	w.resetPreviewZoom()
	st.mu.Lock()
	if st.previewZoom != 1.0 || st.previewScrollX != 0 {
		st.mu.Unlock()
		t.Fatalf("expected resetPreviewZoom to restore 1.0/0, got z=%v x=%d", st.previewZoom, st.previewScrollX)
	}
	st.mu.Unlock()

	w.zoomPreviewAt(anchor, 1.5)
	st.openPreview(otherPath)
	st.mu.Lock()
	if st.previewZoom != 1.0 || st.previewScroll != 0 || st.previewScrollX != 0 {
		st.mu.Unlock()
		t.Fatalf("expected opening a different file to reset zoom/scroll, got z=%v y=%d x=%d", st.previewZoom, st.previewScroll, st.previewScrollX)
	}
	st.mu.Unlock()

	// 5. After GPU texture upload clears CPU previewPages, subsequent frames and
	// zooms must still lay out and render from st.previewTextures.
	st.openPreview(pngPath)
	st.mu.Lock()
	if len(st.previewPages) != 1 {
		st.mu.Unlock()
		t.Fatalf("expected 1 decoded page before texture upload, got %d", len(st.previewPages))
	}
	tex := newUnmanagedImageFromImage(st.previewPages[0])
	defer tex.Deallocate()
	st.previewTextures = []*ebiten.Image{tex}
	st.previewPages = nil
	st.previewTexturesDirty = false
	st.mu.Unlock()

	view.hitRegions = nil
	w.drawChatPanel(view, nil, image.Rect(600, 0, 940, 700), 36)
	uploadedBaseH := st.previewContentHeight
	if uploadedBaseH != baseH {
		t.Fatalf("expected post-upload layout height %d to match pre-upload baseH %d", uploadedBaseH, baseH)
	}
	if !w.zoomPreviewAt(anchor, 2.0) {
		t.Fatal("expected zoomPreviewAt to succeed after CPU previewPages cleared")
	}
	view.hitRegions = nil
	w.drawChatPanel(view, nil, image.Rect(600, 0, 940, 700), 36)
	if st.previewContentHeight <= uploadedBaseH || st.previewContentWidth <= 340 {
		t.Fatalf("expected zoomed layout after CPU page release to stay visible and grow (baseH=%d, h=%d, w=%d)", uploadedBaseH, st.previewContentHeight, st.previewContentWidth)
	}
}

func TestToggleRightSidebarShortcutAndSettings(t *testing.T) {
	cfg := goconfig.Default()
	if cfg.Shortcuts.ToggleRightSidebar == "" {
		t.Fatal("expected non-empty default ToggleRightSidebar shortcut")
	}
	// Ensure ToggleRightSidebar is configured as cmd-r on darwin (or non-empty default on other OSes)
	// and sits adjacent to ToggleSidebar in the same Settings section.
	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	cfg.Shortcuts.ToggleRightSidebar = "cmd-r"
	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	model := gomodel.New()
	wsID := model.CreateWorkspace("proj")
	_, paneID, err := model.CreateTab(wsID, "shell", true)
	if err != nil {
		t.Fatal(err)
	}
	_ = model.InstallTerminal(paneID, gomodel.TerminalMeta{TerminalID: uuid.New(), ProcessName: "zsh"})
	view.state = model.Dump()

	connID := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: connID, Name: "Local", Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}

	view.openSettings()
	leftIdx, rightIdx := -1, -1
	var leftSec, rightSec string
	for i, f := range view.settings.fields {
		if f.group == "Shortcuts" && f.name == "ToggleSidebar" {
			leftIdx = i
			leftSec = settingsSection(f)
		}
		if f.group == "Shortcuts" && f.name == "ToggleRightSidebar" {
			rightIdx = i
			rightSec = settingsSection(f)
		}
	}
	if leftIdx < 0 || rightIdx != leftIdx+1 || leftSec != rightSec {
		t.Fatalf("expected ToggleRightSidebar directly next to ToggleSidebar in same section: left=(%d,%q) right=(%d,%q)", leftIdx, leftSec, rightIdx, rightSec)
	}
	view.settings.visible = false

	w := &EbitengineWindow{multi: manager, scale: 1, views: map[*WorkspaceClient]*nativeView{}}
	defer w.closeAllChatSessions()

	if w.isChatVisible() {
		t.Fatal("expected right sidebar hidden by default")
	}
	if !w.key(view, "cmd-r") || !w.isChatVisible() {
		t.Fatal("expected cmd-r to open right sidebar")
	}
	if !w.key(view, "cmd-r") || w.isChatVisible() {
		t.Fatal("expected second cmd-r to hide right sidebar")
	}
}

func TestPaneContextMenuIgnoresUppercaseNoneMouseTracking(t *testing.T) {
	model := gomodel.New()
	wsID := model.CreateWorkspace("ws-1")
	_, paneID, err := model.CreateTab(wsID, "shell", true)
	if err != nil {
		t.Fatal(err)
	}
	termID := uuid.New()
	if err := model.InstallTerminal(paneID, gomodel.TerminalMeta{TerminalID: termID, ProcessName: "zsh", CWD: t.TempDir()}); err != nil {
		t.Fatal(err)
	}

	cfg := goconfig.Default()
	cfg.Features.MouseReporting = true
	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	view.state = model.Dump()

	w := &EbitengineWindow{scale: 1, views: map[*WorkspaceClient]*nativeView{}}
	paneRect := image.Rect(10, 40, 500, 600)
	term := &terminalClient{}
	w.view(view).panes[paneID] = nativePane{rect: paneRect, term: term, id: paneID}
	view.hitRegions = []automationHit{{Rect: paneRect, Kind: hitPane, ID: paneID}}

	// After a TUI app enables and disables mouse tracking, xterm sets
	// MouseTrackingMode to uppercase "NONE". Right-clicking must still open the
	// pane context menu.
	term.snapshot.MouseTracking = "NONE"
	if !w.tryOpenContextMenu(view, image.Pt(100, 100)) || w.contextMenu == nil || w.contextMenu.paneID != paneID {
		t.Fatalf("expected context menu when MouseTracking=NONE, got %#v", w.contextMenu)
	}

	// Active mouse tracking still defers right-click to the terminal app.
	w.contextMenu = nil
	term.snapshot.MouseTracking = "VT200"
	if w.tryOpenContextMenu(view, image.Pt(100, 100)) || w.contextMenu != nil {
		t.Fatalf("expected context menu suppressed when MouseTracking=VT200, got %#v", w.contextMenu)
	}

	// Lowercase "none" and empty string also open the menu.
	for _, mt := range []string{"", "none"} {
		w.contextMenu = nil
		term.snapshot.MouseTracking = mt
		if !w.tryOpenContextMenu(view, image.Pt(100, 100)) || w.contextMenu == nil || w.contextMenu.paneID != paneID {
			t.Fatalf("expected context menu when MouseTracking=%q, got %#v", mt, w.contextMenu)
		}
	}
}
