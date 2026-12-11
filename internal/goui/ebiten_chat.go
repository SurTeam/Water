package goui

import (
	"fmt"
	"image"
	"image/color"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
	"github.com/hajimehoshi/ebiten/v2/vector"
)

const (
	defaultChatPanelWidth float32 = 320
	minChatPanelWidth     float32 = 240
	maxChatPanelWidth     float32 = 520
)

type chatMessage struct {
	role      string // "user" or "assistant"
	sender    string
	text      string
	timestamp time.Time
}

type chatThread struct {
	messages      []chatMessage
	baselineLines []string
	lastPrompt    string
	awaitingReply bool
	replyMsgIdx   int
}

func (w *EbitengineWindow) ensureChatInit() {
	if !w.chatInitialized {
		w.chatInitialized = true
		w.chatVisible = true
		if w.chatWidth <= 0 {
			w.chatWidth = defaultChatPanelWidth
		}
	}
}

func (w *EbitengineWindow) isChatVisible() bool {
	w.ensureChatInit()
	return w.chatVisible
}

func (w *EbitengineWindow) currentChatWidth() float32 {
	w.ensureChatInit()
	if w.chatWidth <= 0 {
		return defaultChatPanelWidth
	}
	return w.chatWidth
}

func (w *EbitengineWindow) toggleChatPanel() {
	w.ensureChatInit()
	w.chatVisible = !w.chatVisible
	if !w.chatVisible {
		w.chatFocused = false
	}
}

func (w *EbitengineWindow) chatThreadFor(paneID uuid.UUID) *chatThread {
	if w.chatThreads == nil {
		w.chatThreads = make(map[uuid.UUID]*chatThread)
	}
	t := w.chatThreads[paneID]
	if t == nil {
		t = &chatThread{replyMsgIdx: -1}
		w.chatThreads[paneID] = t
	}
	return t
}

func (w *EbitengineWindow) chatTargetContext(c *WorkspaceClient) (paneID, termID uuid.UUID, title, status string, isAgent bool, hostTag string) {
	if c == nil {
		return
	}
	c.mu.RLock()
	state := c.state
	c.mu.RUnlock()
	if state.FocusedPane != nil {
		paneID = *state.FocusedPane
	}
	if id, ok := activeTerminalIDFromState(state); ok {
		termID = id
	}
	// Check if the focused pane has a detected Agent.
	agents := c.sidebarAgents(state)
	for _, a := range agents {
		if a.pane == paneID && paneID != uuid.Nil {
			title = a.label
			if title == "" {
				title = a.kind
			}
			status = a.status
			isAgent = true
			break
		}
	}
	if title == "" {
		if ws := activeWorkspace(state); ws != nil {
			if tab := activeTab(*ws); tab != nil {
				title = tabCommandTitle(*tab)
			}
			if title == "" {
				title = ws.Title
			}
		}
	}
	if title == "" {
		title = c.tr("Terminal")
	}
	// Identify remote host badge if active connection is remote.
	if w.multi != nil {
		activeID := w.multi.ActiveConnectionID()
		for _, host := range w.hosts() {
			if host.entry.ID == activeID && host.entry.Kind == "remote" {
				hostTag = host.entry.Name
				break
			}
		}
	}
	return
}

func captureTerminalLines(term *terminalClient) []string {
	if term == nil {
		return nil
	}
	term.mu.RLock()
	rows := term.snapshot.RowsData
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		var sb strings.Builder
		for _, cell := range row.Cells {
			if cell.Width == 0 {
				continue
			}
			if cell.Text == "" {
				sb.WriteByte(' ')
			} else {
				sb.WriteString(cell.Text)
			}
		}
		lines = append(lines, strings.TrimRight(sb.String(), " \t"))
	}
	term.mu.RUnlock()
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func diffTerminalLines(before, after []string, prompt string) string {
	if len(after) == 0 {
		return ""
	}
	// Find longest common prefix between before and after.
	common := 0
	for common < len(before) && common < len(after) && before[common] == after[common] {
		common++
	}
	var delta []string
	if common < len(after) {
		delta = after[common:]
	} else {
		return ""
	}
	// Trim leading empty lines and echoed prompt line.
	promptTrim := strings.TrimSpace(prompt)
	for len(delta) > 0 {
		line := strings.TrimSpace(delta[0])
		if line == "" {
			delta = delta[1:]
			continue
		}
		if promptTrim != "" && (line == promptTrim || strings.HasSuffix(line, promptTrim)) {
			delta = delta[1:]
			continue
		}
		break
	}
	for len(delta) > 0 && strings.TrimSpace(delta[len(delta)-1]) == "" {
		delta = delta[:len(delta)-1]
	}
	if len(delta) == 0 {
		return ""
	}
	if len(delta) > 28 {
		delta = delta[len(delta)-28:]
	}
	return strings.Join(delta, "\n")
}

func (w *EbitengineWindow) sendChatMessage(c *WorkspaceClient) {
	if c == nil {
		return
	}
	textVal := strings.TrimSpace(w.chatEditor.Text())
	if textVal == "" {
		return
	}
	paneID, termID, title, _, _, _ := w.chatTargetContext(c)
	if paneID == uuid.Nil {
		return
	}
	w.chatEditor.SetText("")
	thread := w.chatThreadFor(paneID)
	thread.messages = append(thread.messages, chatMessage{
		role:      "user",
		sender:    c.tr("You"),
		text:      textVal,
		timestamp: time.Now(),
	})
	if len(thread.messages) > 200 {
		thread.messages = thread.messages[len(thread.messages)-200:]
	}
	c.mu.RLock()
	term := c.terminals[termID]
	c.mu.RUnlock()
	thread.baselineLines = captureTerminalLines(term)
	thread.lastPrompt = textVal
	thread.awaitingReply = true
	thread.replyMsgIdx = -1
	if term != nil {
		payload := strings.ReplaceAll(textVal, "\n", "\r") + "\r"
		c.deliverTerminalInput(term, termID, []byte(payload))
	} else {
		thread.messages = append(thread.messages, chatMessage{
			role:      "assistant",
			sender:    title,
			text:      c.tr("No active terminal"),
			timestamp: time.Now(),
		})
		thread.awaitingReply = false
	}
	w.chatScroll = 1 << 29
}

func (w *EbitengineWindow) syncChatTerminalOutput(c *WorkspaceClient, manual bool) {
	if c == nil {
		return
	}
	paneID, termID, title, _, _, _ := w.chatTargetContext(c)
	if paneID == uuid.Nil || termID == uuid.Nil {
		return
	}
	thread := w.chatThreadFor(paneID)
	if !manual && !thread.awaitingReply {
		return
	}
	c.mu.RLock()
	term := c.terminals[termID]
	c.mu.RUnlock()
	if term == nil {
		return
	}
	after := captureTerminalLines(term)
	var content string
	if manual && !thread.awaitingReply {
		start := max(0, len(after)-20)
		content = strings.TrimSpace(strings.Join(after[start:], "\n"))
	} else {
		content = diffTerminalLines(thread.baselineLines, after, thread.lastPrompt)
	}
	if content == "" {
		return
	}
	if thread.replyMsgIdx >= 0 && thread.replyMsgIdx < len(thread.messages) && !manual {
		thread.messages[thread.replyMsgIdx].text = content
		thread.messages[thread.replyMsgIdx].timestamp = time.Now()
	} else {
		thread.messages = append(thread.messages, chatMessage{
			role:      "assistant",
			sender:    title,
			text:      content,
			timestamp: time.Now(),
		})
		if len(thread.messages) > 200 {
			thread.messages = thread.messages[len(thread.messages)-200:]
		}
		thread.replyMsgIdx = len(thread.messages) - 1
		if manual {
			thread.baselineLines = after
			thread.awaitingReply = false
			w.chatScroll = 1 << 29
		}
	}
}

func (w *EbitengineWindow) clearChatThread(c *WorkspaceClient) {
	if c == nil {
		return
	}
	paneID, _, _, _, _, _ := w.chatTargetContext(c)
	if paneID == uuid.Nil || w.chatThreads == nil {
		return
	}
	delete(w.chatThreads, paneID)
	w.chatScroll = 0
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
	surfaceBg := mixColor(panelBg, fg, .05)
	borderClr := mixColor(panelBg, fg, .11)
	muted := mixColor(panelBg, fg, .48)
	subtle := mixColor(panelBg, fg, .34)
	accent := configColor(cfg.Theme.Accent, 0x8eaeed)

	// Background and crisp 1px left hairline divider.
	nativeRect(dst, r, panelBg)
	nativeRect(dst, image.Rect(r.Min.X, r.Min.Y, r.Min.X+1, r.Max.Y), borderClr)

	// Mirror any fresh terminal output into active chat turn.
	w.syncChatTerminalOutput(c, false)

	paneID, _, targetTitle, targetStatus, isAgent, hostTag := w.chatTargetContext(c)

	// Header bar (aligned with window titlebar height).
	header := image.Rect(r.Min.X+1, r.Min.Y, r.Max.X, r.Min.Y+titleHeight)
	nativeRect(dst, image.Rect(header.Min.X, header.Max.Y-1, header.Max.X, header.Max.Y), borderClr)

	// Header right buttons: close (×), Clear, Sync.
	btnH := w.dp(22)
	btnY := header.Min.Y + (header.Dy()-btnH)/2
	closeBtn := image.Rect(header.Max.X-w.dp(28), btnY, header.Max.X-w.dp(6), btnY+btnH)
	if w.mouse.In(closeBtn) {
		w.round(dst, closeBtn, w.dp(5), surfaceBg)
	}
	w.centeredLabel(dst, c, closeBtn, "×", 13, muted, false)
	w.hit(c, closeBtn, hitChatToggle, uuid.Nil, "chat-close")

	clearW := w.dp(42)
	clearBtn := image.Rect(closeBtn.Min.X-w.dp(4)-clearW, btnY, closeBtn.Min.X-w.dp(4), btnY+btnH)
	if w.mouse.In(clearBtn) {
		w.round(dst, clearBtn, w.dp(5), surfaceBg)
	}
	w.centeredLabel(dst, c, clearBtn, c.tr("Clear"), 10.5, muted, false)
	w.hit(c, clearBtn, hitChatClear, uuid.Nil, "chat-clear")

	syncW := w.dp(40)
	syncBtn := image.Rect(clearBtn.Min.X-w.dp(4)-syncW, btnY, clearBtn.Min.X-w.dp(4), btnY+btnH)
	if w.mouse.In(syncBtn) {
		w.round(dst, syncBtn, w.dp(5), surfaceBg)
	}
	w.centeredLabel(dst, c, syncBtn, c.tr("Sync"), 10.5, muted, false)
	w.hit(c, syncBtn, hitChatSync, uuid.Nil, "chat-sync")

	// Header left: status dot + target title + optional remote host tag.
	titleX := header.Min.X + w.dp(12)
	dotClr := muted
	if isAgent {
		dotClr = chatStatusColor(targetStatus, accent)
	} else {
		dotClr = accent
	}
	if dst != nil {
		cy := float32(header.Min.Y + header.Dy()/2)
		vector.FillCircle(dst, float32(titleX+w.dp(3)), cy, float32(max(2, w.dp(3))), dotClr, true)
	}
	titleX += w.dp(12)
	headerTitle := targetTitle
	if hostTag != "" {
		headerTitle = fmt.Sprintf("%s · %s", targetTitle, hostTag)
	}
	titleRect := image.Rect(titleX, header.Min.Y, max(titleX, syncBtn.Min.X-w.dp(6)), header.Max.Y)
	w.sidebarLabel(dst, c, titleRect, headerTitle, 11.5, fg, true, "left")

	// Composer area pinned at the bottom.
	pad := w.dp(12)
	composerH := w.dp(88)
	composerOuter := image.Rect(r.Min.X+pad, r.Max.Y-pad-composerH, r.Max.X-pad, r.Max.Y-pad)
	w.chatInputRect = composerOuter

	// Message feed area between header and composer.
	listRect := image.Rect(r.Min.X+1, header.Max.Y, r.Max.X, max(header.Max.Y, composerOuter.Min.Y-w.dp(8)))
	w.chatListRect = listRect

	var thread *chatThread
	if paneID != uuid.Nil && w.chatThreads != nil {
		thread = w.chatThreads[paneID]
	}

	if !listRect.Empty() {
		var listImg *ebiten.Image
		if dst != nil {
			listImg = dst.SubImage(listRect.Intersect(dst.Bounds())).(*ebiten.Image)
		}
		if thread == nil || len(thread.messages) == 0 {
			// Minimalist empty state.
			emptyTitle := c.tr("Send a message to the active terminal")
			if isAgent {
				emptyTitle = c.trf("Send a message to %s", targetTitle)
			}
			midY := listRect.Min.Y + listRect.Dy()/2
			w.centeredLabel(listImg, c, image.Rect(listRect.Min.X+pad, midY-w.dp(24), listRect.Max.X-pad, midY-w.dp(4)), emptyTitle, 12, fg, true)
			w.centeredLabel(listImg, c, image.Rect(listRect.Min.X+pad, midY, listRect.Max.X-pad, midY+w.dp(20)), c.tr("Messages are sent directly to the focused pane and mirrored here."), 10, subtle, false)
			w.chatContentHeight = 0
			w.chatScroll = 0
		} else {
			var msgFace text.Face
			lineH := w.dp(16)
			if w.fonts != nil {
				msgFace = w.fonts.face(cfg.UI.UIFontFamily, float64(w.dp(11.5)), false, false, false)
				lineH = max(w.dp(16), int(msgFace.Metrics().HAscent+msgFace.Metrics().HDescent)+w.dp(4))
			}
			innerW := max(w.dp(60), listRect.Dx()-2*pad)
			bubblePadX, bubblePadY := w.dp(10), w.dp(8)
			msgGap := w.dp(12)

			type renderedMsg struct {
				msg   chatMessage
				lines []string
				h     int
				user  bool
			}
			items := make([]renderedMsg, 0, len(thread.messages))
			totalH := pad
			for _, m := range thread.messages {
				isUser := m.role == "user"
				maxW := innerW - 2*bubblePadX
				if isUser {
					maxW = max(w.dp(60), int(float64(innerW)*0.84)-2*bubblePadX)
				}
				lines := wrapChatText(m.text, msgFace, maxW)
				h := w.dp(14) + len(lines)*lineH + 2*bubblePadY
				items = append(items, renderedMsg{msg: m, lines: lines, h: h, user: isUser})
				totalH += h + msgGap
			}
			totalH += pad
			w.chatContentHeight = totalH
			maxScroll := max(0, totalH-listRect.Dy())
			w.chatScroll = min(max(0, w.chatScroll), maxScroll)

			y := listRect.Min.Y + pad - w.chatScroll
			userBubbleBg := mixColor(panelBg, fg, .09)
			userBubbleBorder := mixColor(panelBg, fg, .15)
			for _, it := range items {
				boxTop := y
				boxBottom := y + it.h
				if boxBottom >= listRect.Min.Y && boxTop <= listRect.Max.Y {
					meta := it.msg.sender + " · " + it.msg.timestamp.Format("15:04")
					if it.user {
						// Measure widest wrapped line for a snug right-aligned user bubble.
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
						metaRect := image.Rect(bx0, boxTop, bx1, boxTop+w.dp(13))
						w.sidebarLabel(listImg, c, metaRect, meta, 9.5, subtle, false, "right")
						bubble := image.Rect(bx0, boxTop+w.dp(15), bx1, boxBottom)
						w.round(listImg, bubble, w.dp(9), userBubbleBorder)
						w.round(listImg, bubble.Inset(1), w.dp(8), userBubbleBg)
						ly := bubble.Min.Y + bubblePadY
						for _, ln := range it.lines {
							w.label(listImg, c, image.Rect(bubble.Min.X+bubblePadX, ly, bubble.Max.X-bubblePadX, ly+lineH), ln, 11.5, fg, false)
							ly += lineH
						}
					} else {
						bx0 := listRect.Min.X + pad
						bx1 := listRect.Max.X - pad
						metaRect := image.Rect(bx0, boxTop, bx1, boxTop+w.dp(13))
						w.sidebarLabel(listImg, c, metaRect, meta, 9.5, subtle, false, "left")
						// Clean assistant prose block with subtle left accent rule.
						bodyTop := boxTop + w.dp(16)
						nativeRect(listImg, image.Rect(bx0, bodyTop+w.dp(2), bx0+w.dp(2), boxBottom-w.dp(4)), mixColor(panelBg, accent, .55))
						ly := bodyTop + w.dp(2)
						for _, ln := range it.lines {
							w.label(listImg, c, image.Rect(bx0+w.dp(10), ly, bx1, ly+lineH), ln, 11.5, mixColor(fg, panelBg, .08), false)
							ly += lineH
						}
					}
				}
				y = boxBottom + msgGap
			}

			// Slim scrollbar when content overflows.
			if maxScroll > 0 && listImg != nil {
				barW := max(2, w.dp(3))
				barH := max(w.dp(20), listRect.Dy()*listRect.Dy()/totalH)
				barY := listRect.Min.Y + (listRect.Dy()-barH)*w.chatScroll/maxScroll
				bar := image.Rect(listRect.Max.X-barW-w.dp(3), barY, listRect.Max.X-w.dp(3), barY+barH)
				w.round(listImg, bar, barW/2, mixColor(panelBg, fg, .22))
			}
		}
	}

	// Draw bottom composer box.
	compBorder := mixColor(panelBg, fg, .14)
	if w.chatFocused {
		compBorder = mixColor(panelBg, accent, .65)
	}
	compFill := mixColor(panelBg, fg, .04)
	w.round(dst, composerOuter, w.dp(10), compBorder)
	w.round(dst, composerOuter.Inset(1), w.dp(9), compFill)

	// Input text area (upper portion of composer).
	toolbarH := w.dp(28)
	inputArea := image.Rect(composerOuter.Min.X+w.dp(10), composerOuter.Min.Y+w.dp(8), composerOuter.Max.X-w.dp(10), composerOuter.Max.Y-toolbarH)
	w.hit(c, composerOuter, hitChatField, uuid.Nil, "chat-input")

	rawText := w.chatEditor.Text()
	displayText := rawText
	if w.chatFocused && w.composition != "" {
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
	if displayText == "" {
		placeholder := c.tr("Message terminal…")
		if isAgent {
			placeholder = c.trf("Message %s…", targetTitle)
		}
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
	if w.chatFocused && dst != nil && (time.Now().UnixMilli()/530%2 == 0 || w.composition != "") {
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
		if inputFace != nil {
			tw, _ = text.Measure(lastLine, inputFace, 0)
		}
		cx := min(inputArea.Max.X-1, inputArea.Min.X+int(tw))
		cy := inputArea.Min.Y + rowIdx*inputLineH
		nativeRect(dst, image.Rect(cx, cy, cx+max(1, w.dp(1.5)), min(inputArea.Max.Y, cy+inputLineH-w.dp(2))), fg)
	}

	// Composer bottom toolbar: left target pill, right send button (↑).
	barY := composerOuter.Max.Y - toolbarH
	sendSize := w.dp(22)
	sendRect := image.Rect(composerOuter.Max.X-w.dp(8)-sendSize, barY+(toolbarH-sendSize)/2, composerOuter.Max.X-w.dp(8), barY+(toolbarH+sendSize)/2)
	hasText := strings.TrimSpace(rawText) != ""
	sendBg := mixColor(compFill, fg, .10)
	sendFg := subtle
	if hasText {
		sendBg = fg
		sendFg = panelBg
	}
	w.round(dst, sendRect, sendSize/2, sendBg)
	w.centeredLabel(dst, c, sendRect, "↑", 12, sendFg, true)
	w.hit(c, sendRect, hitChatSend, uuid.Nil, "chat-send")

	// Target badge on the bottom-left of composer.
	badgeRect := image.Rect(composerOuter.Min.X+w.dp(10), barY, max(composerOuter.Min.X+w.dp(10), sendRect.Min.X-w.dp(8)), composerOuter.Max.Y-w.dp(2))
	badgeText := targetTitle
	if isAgent && targetStatus != "" {
		badgeText = fmt.Sprintf("%s · %s", targetTitle, c.tr(targetStatus))
	}
	w.sidebarLabel(dst, c, badgeRect, badgeText, 10, subtle, false, "left")
}

func chatStatusColor(status string, accent color.NRGBA) color.NRGBA {
	switch status {
	case "Running":
		return color.NRGBA{R: 0x6c, G: 0xc8, B: 0x8a, A: 0xff}
	case "Paused":
		return color.NRGBA{R: 0xe5, G: 0x95, B: 0x4b, A: 0xff}
	case "Error":
		return color.NRGBA{R: 0xef, G: 0x7d, B: 0x83, A: 0xff}
	case "Completed":
		return accent
	default:
		return color.NRGBA{R: 0x8e, G: 0x8e, B: 0x96, A: 0xff}
	}
}
