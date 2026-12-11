package goui

import (
	"regexp"
	"strings"
)

type tuiPhase uint8

const (
	tuiPhaseIdle tuiPhase = iota
	tuiPhaseBooting
	tuiPhaseReady
	tuiPhaseSubmitting
	tuiPhaseRunning
	tuiPhaseWaitingUser
	tuiPhaseExited
)

func (p tuiPhase) String() string {
	switch p {
	case tuiPhaseIdle:
		return "idle"
	case tuiPhaseBooting:
		return "booting"
	case tuiPhaseReady:
		return "ready"
	case tuiPhaseSubmitting:
		return "submitting"
	case tuiPhaseRunning:
		return "running"
	case tuiPhaseWaitingUser:
		return "waiting_user"
	case tuiPhaseExited:
		return "exited"
	default:
		return "unknown"
	}
}

type tuiChoice struct {
	key   string // key sequence to send (e.g. "1\r", "\r", "\x1b")
	label string
}

type tuiWaitingPrompt struct {
	kind    string // "trust", "approval", "question", "choice"
	summary string
	choices []tuiChoice
}

type tuiScreenState struct {
	ready            bool
	busy             bool
	autoSkip         bool // non-destructive startup banner (e.g. codex update check)
	waiting          *tuiWaitingPrompt
	footerTail       string
	detectedModel    string
	detectedThinking string
}

var (
	reQuestionHeader = regexp.MustCompile(`(?m)^[ \t]*Question \d+/\d+:`)
	reNumberedChoice = regexp.MustCompile(`^[ \t]*(?:[>❯›]\s*)?(\d+)\.\s+(.+?)\s*$`)
	reClaudeEffort   = regexp.MustCompile(`(?i)\b(low|medium|high|max)\s*(?:effort|·\s*/effort)`)
	reCodexModel     = regexp.MustCompile(`(?i)model:\s*([a-zA-Z0-9._:/-]+)(?:\s+(low|medium|high|xhigh))?`)
	rePiModelLine    = regexp.MustCompile(`^([a-zA-Z0-9._-]+/[a-zA-Z0-9._:-]+)(?:\s*\((off|minimal|low|medium|high|xhigh)\))?\s*·`)
)

func nonEmptyScreenLines(screen string) []string {
	raw := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(raw))
	for _, l := range raw {
		if t := strings.TrimSpace(l); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func screenTailSummary(lines []string, maxLines int) string {
	if len(lines) == 0 {
		return ""
	}
	start := max(0, len(lines)-maxLines)
	tail := lines[start:]
	return strings.Join(tail, " · ")
}

// classifyTUIScreen inspects a managed TUI's rendered terminal screen (focusing
// on the bottom footer lines so quoted text in assistant replies cannot trigger
// false positives, matching agy-tui's promptKind discipline).
func classifyTUIScreen(provider, screen string, oscProgress int, oscReported bool) tuiScreenState {
	lines := nonEmptyScreenLines(screen)
	if len(lines) == 0 {
		return tuiScreenState{}
	}
	footStart := max(0, len(lines)-6)
	footLines := lines[footStart:]
	foot := strings.Join(footLines, "\n")
	footLow := strings.ToLower(foot)
	allLow := strings.ToLower(screen)

	st := tuiScreenState{
		footerTail: screenTailSummary(footLines, 2),
	}
	st.detectedModel, st.detectedThinking = extractTUIModelAndEffort(provider, lines)

	// 1. Codex startup update prompt: safe to auto-skip with Escape.
	if provider == "codex" && (strings.Contains(footLow, "esc skip") || (strings.Contains(allLow, "update now") && strings.Contains(footLow, "enter continue"))) {
		st.autoSkip = true
		return st
	}

	// 2. Folder trust dialog (Claude Code / Codex / agy): never auto-approve silently;
	// inspect which option is currently highlighted (Claude defaults to "❯ No, exit"
	// above "Yes, I trust this folder") and compute the exact arrow + Enter sequence.
	if !strings.Contains(allLow, "didn't start because this folder isn't trusted") &&
		(strings.Contains(allLow, "trust this folder") || strings.Contains(allLow, "do you trust the contents") || strings.Contains(allLow, "trust this directory")) &&
		(strings.Contains(footLow, "yes,") || strings.Contains(footLow, "trust") || strings.Contains(footLow, "enter")) {
		trustKey := trustApproveKeySequence(lines)
		st.waiting = &tuiWaitingPrompt{
			kind:    "trust",
			summary: "TUI asks to trust this folder",
			choices: []tuiChoice{
				{key: trustKey, label: "Trust folder"},
				{key: "\x1b", label: "Cancel (Esc)"},
			},
		}
		return st
	}

	// 3. Tool / permission approval prompt in footer.
	if isApprovalFooter(footLow) {
		choices := parseNumberedChoices(footLines)
		if len(choices) == 0 {
			choices = []tuiChoice{
				{key: "\r", label: "Approve (Enter)"},
				{key: "\x1b", label: "Deny (Esc)"},
			}
		}
		st.waiting = &tuiWaitingPrompt{
			kind:    "approval",
			summary: "TUI waiting for approval",
			choices: choices,
		}
		return st
	}

	// 4. Interactive question / choice menu in footer (ignore autocomplete popups with "tab Complete").
	if !strings.Contains(footLow, "tab complete") {
		if reQuestionHeader.MatchString(screen) && (strings.Contains(footLow, "esc") || strings.Contains(footLow, "enter")) {
			choices := parseNumberedChoices(footLines)
			if len(choices) == 0 {
				choices = []tuiChoice{
					{key: "\r", label: "Confirm"},
					{key: "\x1b", label: "Skip"},
				}
			}
			st.waiting = &tuiWaitingPrompt{
				kind:    "question",
				summary: "TUI asked a question",
				choices: choices,
			}
			return st
		}
		if (strings.Contains(footLow, "↑/↓") || strings.Contains(footLow, "navigate")) && strings.Contains(footLow, "enter") {
			choices := parseNumberedChoices(footLines)
			if len(choices) > 0 {
				st.waiting = &tuiWaitingPrompt{
					kind:    "choice",
					summary: "TUI waiting for selection",
					choices: choices,
				}
				return st
			}
		}
	}

	// 5. Busy / actively running turn detection (OSC 9;4 + footer cues).
	if oscReported && (oscProgress == 1 || oscProgress == 3) {
		st.busy = true
		return st
	}
	if strings.Contains(footLow, "esc to interrupt") || strings.Contains(footLow, "esc to cancel") ||
		strings.Contains(footLow, "ctrl+c to interrupt") || strings.Contains(footLow, "thinking…") ||
		strings.Contains(footLow, "working…") {
		st.busy = true
		return st
	}

	// 6. Provider-specific ready prompt detection.
	switch provider {
	case "claude":
		// Claude shows ❯ prompt once boot finishes.
		st.ready = strings.Contains(screen, "❯")
	case "codex":
		if strings.Contains(footLow, "loading") && !strings.Contains(screen, "›") {
			st.ready = false
		} else {
			st.ready = strings.Contains(screen, "›") || strings.Contains(allLow, "ask codex")
		}
	default: // pi
		st.ready = len(lines) > 0
	}
	return st
}

func extractTUIModelAndEffort(provider string, lines []string) (model, effort string) {
	switch provider {
	case "claude":
		for _, l := range lines {
			if effort == "" {
				if m := reClaudeEffort.FindStringSubmatch(l); len(m) >= 2 {
					effort = strings.ToLower(m[1])
				}
			}
			// Status bar format: "<Model> · <endpoint> | CTX ..."
			if model == "" && strings.Contains(l, "| CTX") {
				left := strings.TrimSpace(strings.SplitN(l, "|", 2)[0])
				if idx := strings.Index(left, "·"); idx > 0 {
					left = strings.TrimSpace(left[:idx])
				}
				if left != "" {
					model = left
				}
			}
		}
	case "pi":
		for i := len(lines) - 1; i >= 0; i-- {
			if m := rePiModelLine.FindStringSubmatch(lines[i]); len(m) >= 2 {
				model = m[1]
				if len(m) >= 3 && m[2] != "" {
					effort = strings.ToLower(m[2])
				}
				break
			}
		}
	case "codex":
		for _, l := range lines {
			if m := reCodexModel.FindStringSubmatch(l); len(m) >= 2 {
				model = m[1]
				if len(m) >= 3 && m[2] != "" {
					effort = strings.ToLower(m[2])
				}
				break
			}
		}
	}
	return
}

func hasMenuCursorPrefix(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "❯") || strings.HasPrefix(trimmed, ">") || strings.HasPrefix(trimmed, "›")
}

// trustApproveKeySequence finds the current cursor row and the "Yes, ... trust"
// option row in a folder-trust menu and returns the arrow keys + Enter needed to
// select it (e.g. "\x1b[B\r" when "❯ No, exit" is above "Yes, I trust this folder").
func trustApproveKeySequence(lines []string) string {
	type opt struct {
		picked bool
		isYes  bool
	}
	var opts []opt
	for _, l := range lines {
		low := strings.ToLower(strings.TrimSpace(l))
		stripped := strings.TrimSpace(strings.TrimLeft(low, ">❯› "))
		if strings.HasPrefix(stripped, "1.") || strings.HasPrefix(stripped, "2.") || strings.HasPrefix(stripped, "3.") {
			stripped = strings.TrimSpace(stripped[2:])
		}
		if strings.HasPrefix(stripped, "yes,") && strings.Contains(stripped, "trust") {
			opts = append(opts, opt{picked: hasMenuCursorPrefix(l), isYes: true})
		} else if strings.HasPrefix(stripped, "no,") && (strings.Contains(stripped, "exit") || strings.Contains(stripped, "cancel") || strings.Contains(stripped, "don't") || strings.Contains(stripped, "not")) {
			opts = append(opts, opt{picked: hasMenuCursorPrefix(l), isYes: false})
		}
	}
	pickedIdx, yesIdx := -1, -1
	for i, o := range opts {
		if o.picked {
			pickedIdx = i
		}
		if o.isYes {
			yesIdx = i
		}
	}
	if pickedIdx < 0 || yesIdx < 0 {
		return "\r"
	}
	var sb strings.Builder
	for i := pickedIdx; i < yesIdx; i++ {
		sb.WriteString("\x1b[B") // Down arrow
	}
	for i := yesIdx; i < pickedIdx; i++ {
		sb.WriteString("\x1b[A") // Up arrow
	}
	sb.WriteByte('\r')
	return sb.String()
}

func isApprovalFooter(footLow string) bool {
	if strings.Contains(footLow, "esc to cancel") && strings.Contains(footLow, "yes") {
		return true
	}
	if strings.Contains(footLow, "do you want to proceed") || strings.Contains(footLow, "allow once") ||
		strings.Contains(footLow, "allow always") || strings.Contains(footLow, "approve this") ||
		strings.Contains(footLow, "(y/n)") || strings.Contains(footLow, "[y/n]") {
		return true
	}
	return false
}

func debugTUIKeyBytes(spec string) []byte {
	if strings.HasPrefix(spec, "text:") {
		return []byte(strings.TrimPrefix(spec, "text:"))
	}
	switch strings.ToLower(strings.TrimSpace(spec)) {
	case "enter", "return":
		return []byte{'\r'}
	case "escape":
		return []byte{0x1b}
	case "backspace":
		return []byte{0x7f}
	case "tab":
		return []byte{'\t'}
	case "shift-tab":
		return []byte("\x1b[Z")
	case "up":
		return []byte("\x1b[A")
	case "down":
		return []byte("\x1b[B")
	case "right":
		return []byte("\x1b[C")
	case "left":
		return []byte("\x1b[D")
	case "ctrl-c":
		return []byte{0x03}
	case "ctrl-d":
		return []byte{0x04}
	}
	return nil
}

func parseNumberedChoices(lines []string) []tuiChoice {
	var out []tuiChoice
	for _, l := range lines {
		m := reNumberedChoice.FindStringSubmatch(l)
		if len(m) == 3 {
			num := m[1]
			lbl := strings.TrimSpace(m[2])
			if len([]rune(lbl)) > 20 {
				lbl = string([]rune(lbl)[:19]) + "…"
			}
			out = append(out, tuiChoice{
				key:   num + "\r",
				label: num + ". " + lbl,
			})
			if len(out) >= 4 {
				break
			}
		}
	}
	return out
}

// extractTUIPromptText reads the user's current unsent input line from a managed
// TUI screen (Claude Code, Codex, Pi) right before Enter is pressed, ignoring
// placeholder hints, slash commands, and dialog cursors.
func extractTUIPromptText(provider, screen string) string {
	lines := nonEmptyScreenLines(screen)
	if len(lines) == 0 {
		return ""
	}
	start := max(0, len(lines)-16)
	tail := lines[start:]
	for i := len(tail) - 1; i >= 0; i-- {
		line := strings.TrimSpace(tail[i])
		var rest string
		matched := false
		for _, prefix := range []string{"❯", "›", ">"} {
			if strings.HasPrefix(line, prefix) {
				rest = strings.TrimSpace(strings.TrimPrefix(line, prefix))
				matched = true
				break
			}
		}
		if !matched || rest == "" {
			continue
		}
		// Skip dialog selection cursors like "❯ 1. Yes, ..." or "❯ No, exit".
		if reNumberedChoice.MatchString(line) {
			continue
		}
		low := strings.ToLower(rest)
		if strings.HasPrefix(low, "yes,") || strings.HasPrefix(low, "no,") ||
			strings.HasPrefix(low, "allow ") || strings.HasPrefix(low, "deny ") {
			continue
		}
		if isTUIPlaceholderPrompt(provider, rest) {
			continue
		}
		if strings.HasPrefix(rest, "/") {
			return ""
		}
		// Collect wrapped continuation lines until the prompt footer divider/status line.
		var parts []string
		parts = append(parts, rest)
		for j := i + 1; j < len(tail); j++ {
			next := strings.TrimSpace(tail[j])
			if isTUIPromptBoundaryLine(next) {
				break
			}
			parts = append(parts, next)
		}
		return strings.TrimSpace(strings.Join(parts, "\n"))
	}
	return ""
}

func isTUIPlaceholderPrompt(provider, text string) bool {
	low := strings.ToLower(strings.TrimSpace(text))
	if low == "" {
		return true
	}
	if strings.HasPrefix(low, "try \"") || strings.HasPrefix(low, "ask codex") ||
		strings.HasPrefix(low, "ask anything") || strings.HasPrefix(low, "type a message") ||
		strings.HasPrefix(low, "send a message") || strings.HasPrefix(low, "explain this codebase") {
		return true
	}
	return false
}

func isTUIPromptBoundaryLine(line string) bool {
	if line == "" {
		return true
	}
	// Horizontal rules / box borders / footer status lines.
	if strings.HasPrefix(line, "───") || strings.HasPrefix(line, "---") ||
		strings.HasPrefix(line, "━━━") || strings.HasPrefix(line, "╰") ||
		strings.HasPrefix(line, "└") || strings.HasPrefix(line, "╭") ||
		strings.HasPrefix(line, "┌") {
		return true
	}
	low := strings.ToLower(line)
	if strings.Contains(low, "ctx ") || strings.Contains(low, "/effort") ||
		strings.Contains(low, "esc to interrupt") || strings.Contains(low, "for shortcuts") ||
		strings.Contains(low, "enter to confirm") || strings.Contains(low, "tab complete") ||
		strings.Contains(low, "% left") || strings.Contains(low, "model:") ||
		rePiModelLine.MatchString(line) {
		return true
	}
	return false
}

