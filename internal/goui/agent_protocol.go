package goui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/SurTeam/Water/internal/gopty"
	"github.com/SurTeam/Water/internal/govt"
	"github.com/google/uuid"
)

var chatProtocolProviders = []string{"claude", "pi", "codex"}

var (
	claudeModels          = []string{"", "sonnet", "opus", "haiku"}
	claudeEfforts         = []string{"", "low", "medium", "high"}
	claudePermissionModes = []string{"default", "plan", "acceptEdits", "bypassPermissions"}

	codexModels      = []string{"", "gpt-5.3-codex", "gpt-5.4", "o3"}
	codexReasoning   = []string{"", "low", "medium", "high", "xhigh"}
	codexSandboxes   = []string{"workspace-write", "read-only", "danger-full-access"}
	piModels         = []string{"", "claude-sonnet-4-5", "claude-opus-4-5", "gemini-2.5-pro"}
	piThinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh"}
)

type piModelOption struct {
	provider string
	id       string
	name     string
}

type chatToolCall struct {
	id      string
	name    string
	summary string
	output  string
	done    bool
	isError bool
}

type chatSessionOptions struct {
	model          string
	thinking       string
	permissionMode string // Claude only
	sandbox        string // Codex only
	resumeLast     bool
}

func defaultOptionsForProvider(provider string) chatSessionOptions {
	switch provider {
	case "claude":
		return chatSessionOptions{permissionMode: "default"}
	case "codex":
		return chatSessionOptions{sandbox: "workspace-write"}
	default:
		return chatSessionOptions{}
	}
}

func cycleStringOption(list []string, current string) string {
	for i, v := range list {
		if v == current {
			return list[(i+1)%len(list)]
		}
	}
	if len(list) > 0 {
		return list[0]
	}
	return current
}

func chatProviderDisplayName(provider string) string {
	switch provider {
	case "claude":
		return "Claude"
	case "pi":
		return "Pi"
	case "codex":
		return "Codex"
	default:
		return provider
	}
}

func resolveAgentBinary(provider string) (string, error) {
	if p, err := exec.LookPath(provider); err == nil {
		return p, nil
	}
	home, _ := os.UserHomeDir()
	candidates := []string{
		"/opt/homebrew/bin/" + provider,
		"/usr/local/bin/" + provider,
	}
	if home != "" {
		candidates = append([]string{
			home + "/.local/bin/" + provider,
			home + "/.bun/bin/" + provider,
			home + "/bin/" + provider,
		}, candidates...)
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c, nil
		}
	}
	return "", fmt.Errorf("%s CLI not found in PATH", provider)
}

func detectAvailableProvider(preferred string) string {
	if preferred != "" {
		if _, err := resolveAgentBinary(preferred); err == nil {
			return preferred
		}
	}
	for _, p := range chatProtocolProviders {
		if _, err := resolveAgentBinary(p); err == nil {
			return p
		}
	}
	if preferred != "" {
		return preferred
	}
	return "claude"
}

// protocolSession drives Claude Code, Pi, and Codex uniformly by running each
// Agent's real interactive TUI inside a Water-managed PTY (gopty + govt) and
// rendering its exact bound session transcript into Water's structured chat UI.
type protocolSession struct {
	mu              sync.Mutex
	startMu         sync.Mutex
	provider        string
	cwd             string
	onChange        func()
	ptySess         *gopty.Session
	emuMu           sync.Mutex
	emu             *govt.Emulator
	watchCancel     context.CancelFunc
	startedAt       time.Time
	lastPTYOutput   time.Time
	lastNotifyAt    time.Time
	lastLaunchCmd   string
	lastDebugLines  []string
	phase           tuiPhase
	waitingPrompt   *tuiWaitingPrompt
	queuedPrompt    string
	oscProgress     int
	oscReported     bool
	tuiReady        bool
	opts            chatSessionOptions
	active          bool
	sessionID       string
	sessionPath     string
	fileModTime     time.Time
	fileSize        int64
	model           string
	thinking        string
	availableModels []piModelOption
	running         bool
	turnStartCount  int
	lastError       string
	statusNote      string
	messages        []chatMessage
	pendingUser     []chatMessage
	autoScroll      bool
	closed          bool
}

func newProtocolSession(provider, cwd string, onChange func()) *protocolSession {
	return &protocolSession{
		provider:   provider,
		cwd:        cwd,
		onChange:   onChange,
		opts:       defaultOptionsForProvider(provider),
		autoScroll: true,
	}
}

func (s *protocolSession) notify() {
	if s.onChange != nil {
		s.onChange()
	}
}

type protocolSnapshot struct {
	messages        []chatMessage
	opts            chatSessionOptions
	active          bool
	phase           tuiPhase
	waitingPrompt   *tuiWaitingPrompt
	model           string
	thinking        string
	sessionID       string
	sessionPath     string
	availableModels []piModelOption
	lastError       string
	statusNote      string
	running         bool
	autoScroll      bool
}

func (s *protocolSession) snapshot() protocolSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	msgs := make([]chatMessage, 0, len(s.messages)+len(s.pendingUser))
	for _, m := range s.messages {
		if len(m.tools) > 0 {
			m.tools = append([]chatToolCall(nil), m.tools...)
		}
		msgs = append(msgs, m)
	}
	msgs = append(msgs, s.pendingUser...)
	var wp *tuiWaitingPrompt
	if s.waitingPrompt != nil {
		cp := *s.waitingPrompt
		cp.choices = append([]tuiChoice(nil), s.waitingPrompt.choices...)
		wp = &cp
	}
	snap := protocolSnapshot{
		messages:        msgs,
		opts:            s.opts,
		active:          s.active,
		phase:           s.phase,
		waitingPrompt:   wp,
		model:           s.model,
		thinking:        s.thinking,
		sessionID:       s.sessionID,
		sessionPath:     s.sessionPath,
		availableModels: append([]piModelOption(nil), s.availableModels...),
		lastError:       s.lastError,
		statusNote:      s.statusNote,
		running:         s.running,
		autoScroll:      s.autoScroll,
	}
	s.autoScroll = false
	return snap
}

func (s *protocolSession) isActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

func (s *protocolSession) toggleToolExpanded(msgIdx int) {
	s.mu.Lock()
	if msgIdx >= 0 && msgIdx < len(s.messages) && s.messages[msgIdx].role == "tool" {
		s.messages[msgIdx].expanded = !s.messages[msgIdx].expanded
	}
	s.mu.Unlock()
	s.notify()
}

func (s *protocolSession) applyOption(key string) {
	s.mu.Lock()
	switch s.provider {
	case "claude":
		switch key {
		case "model":
			s.opts.model = cycleStringOption(claudeModels, s.opts.model)
		case "thinking":
			s.opts.thinking = cycleStringOption(claudeEfforts, s.opts.thinking)
		case "permission":
			s.opts.permissionMode = cycleStringOption(claudePermissionModes, s.opts.permissionMode)
		}
	case "codex":
		switch key {
		case "model":
			s.opts.model = cycleStringOption(codexModels, s.opts.model)
		case "thinking":
			s.opts.thinking = cycleStringOption(codexReasoning, s.opts.thinking)
		case "sandbox":
			s.opts.sandbox = cycleStringOption(codexSandboxes, s.opts.sandbox)
		}
	case "pi":
		switch key {
		case "model":
			s.opts.model = cycleStringOption(piModels, s.opts.model)
		case "thinking":
			s.opts.thinking = cycleStringOption(piThinkingLevels, s.opts.thinking)
		}
	}
	s.mu.Unlock()
	s.restartTUIProcess()
	s.notify()
}

func (s *protocolSession) setOptionValue(key, value string) {
	s.mu.Lock()
	if key == "compact" && s.provider == "pi" {
		s.statusNote = "Compacting…"
		s.mu.Unlock()
		s.notify()
		go s.writeRawToTUI([]byte("/compact\r"))
		return
	}
	switch key {
	case "model":
		s.opts.model = value
		s.model = value
	case "thinking":
		s.opts.thinking = value
		s.thinking = value
	case "permission":
		s.opts.permissionMode = value
	case "sandbox":
		s.opts.sandbox = value
	}
	active := s.active
	s.mu.Unlock()

	if active {
		s.restartTUIProcess()
		go s.ensureTUIRunning()
	}
	s.notify()
}

func (s *protocolSession) setCWD(cwd string) {
	if cwd == "" {
		return
	}
	s.mu.Lock()
	s.cwd = cwd
	s.mu.Unlock()
}

func (s *protocolSession) startNewSession() {
	s.stopTUIProcess()
	newID := uuid.New().String()

	s.mu.Lock()
	s.active = true
	s.messages = nil
	s.pendingUser = nil
	s.sessionID = ""
	s.sessionPath = ""
	s.fileModTime = time.Time{}
	s.fileSize = 0
	s.lastError = ""
	s.statusNote = ""
	s.lastDebugLines = nil
	s.running = false
	s.phase = tuiPhaseBooting
	s.startedAt = time.Now()
	if s.provider == "claude" || s.provider == "pi" {
		s.sessionID = newID
		s.sessionPath = buildNewSessionPath(s.provider, s.cwd, newID, "")
	}
	s.autoScroll = true
	s.mu.Unlock()

	go s.ensureTUIRunning()
	s.notify()
}

func (s *protocolSession) resumeSession(item protocolSessionItem) {
	s.stopTUIProcess()
	history, histModel := loadSessionHistoryMessages(s.provider, item.path)
	var modTime time.Time
	var size int64
	if info, err := os.Stat(item.path); err == nil {
		modTime = info.ModTime()
		size = info.Size()
	}

	s.mu.Lock()
	s.active = true
	s.messages = history
	s.pendingUser = nil
	if histModel != "" && s.model == "" {
		s.model = histModel
	}
	s.sessionID = item.id
	s.sessionPath = item.path
	s.fileModTime = modTime
	s.fileSize = size
	s.lastError = ""
	s.statusNote = ""
	s.lastDebugLines = nil
	s.running = false
	s.phase = tuiPhaseBooting
	s.startedAt = time.Now()
	s.autoScroll = true
	s.mu.Unlock()

	go s.ensureTUIRunning()
	s.notify()
}

// buildLaunchArgsLocked builds interactive TUI CLI arguments uniformly for all 3 Agents.
func (s *protocolSession) buildLaunchArgsLocked() []string {
	switch s.provider {
	case "claude":
		var args []string
		if s.sessionID != "" {
			if _, err := os.Stat(s.sessionPath); err == nil {
				args = append(args, "--resume", s.sessionID)
			} else {
				args = append(args, "--session-id", s.sessionID)
			}
		}
		if s.opts.model != "" {
			args = append(args, "--model", s.opts.model)
		}
		if s.opts.thinking != "" {
			args = append(args, "--effort", s.opts.thinking)
		}
		if s.opts.permissionMode != "" && s.opts.permissionMode != "default" {
			args = append(args, "--permission-mode", s.opts.permissionMode)
		}
		return args
	case "pi":
		var args []string
		if s.sessionPath != "" {
			args = append(args, "--session", s.sessionPath)
		} else if s.sessionID != "" {
			args = append(args, "--session-id", s.sessionID)
		}
		if s.opts.model != "" {
			args = append(args, "--model", s.opts.model)
		}
		if s.opts.thinking != "" {
			args = append(args, "--thinking", s.opts.thinking)
		}
		return args
	case "codex":
		var args []string
		if s.sessionID != "" {
			args = append(args, "resume", s.sessionID)
		}
		args = append(args, "-c", "check_for_update_on_startup=false")
		if s.opts.model != "" {
			args = append(args, "-m", s.opts.model)
		}
		if s.opts.thinking != "" {
			args = append(args, "-c", "model_reasoning_effort="+s.opts.thinking)
		}
		if s.opts.sandbox != "" && s.sessionID == "" {
			args = append(args, "-s", s.opts.sandbox)
		}
		return args
	default:
		return nil
	}
}

func (s *protocolSession) ensureTUIRunning() error {
	// Serialize process startup so concurrent callers (startNewSession + sendPrompt)
	// can never spawn duplicate TUI instances for the same --session-id.
	s.startMu.Lock()
	defer s.startMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return fmt.Errorf("session closed")
	}
	if s.ptySess != nil {
		s.mu.Unlock()
		return nil
	}
	bin, err := resolveAgentBinary(s.provider)
	if err != nil {
		s.lastError = err.Error()
		s.phase = tuiPhaseExited
		s.mu.Unlock()
		s.notify()
		return err
	}
	args := s.buildLaunchArgsLocked()
	cwd := s.cwd
	s.lastLaunchCmd = s.provider + " " + strings.Join(args, " ")
	s.mu.Unlock()

	cmd := exec.Command(bin, args...)
	if cwd != "" {
		if info, err := os.Stat(cwd); err == nil && info.IsDir() {
			cmd.Dir = cwd
		}
	}
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor")
	ptySess, err := gopty.Start(cmd, &gopty.Size{Cols: 120, Rows: 40})
	if err != nil {
		s.setError(err.Error())
		return err
	}
	emu := govt.New(120, 40, 200)
	ctx, cancel := context.WithCancel(context.Background())

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cancel()
		_ = ptySess.Kill()
		_ = ptySess.Close()
		emu.Close()
		return fmt.Errorf("session closed")
	}
	s.ptySess = ptySess
	s.emu = emu
	s.watchCancel = cancel
	s.phase = tuiPhaseBooting
	s.waitingPrompt = nil
	s.tuiReady = false
	s.lastPTYOutput = time.Time{}
	s.lastError = ""
	s.mu.Unlock()

	go s.readPTYLoop(ptySess, emu)
	go s.watchTranscriptLoop(ctx)
	s.notify()
	return nil
}

func (s *protocolSession) readPTYLoop(ptySess *gopty.Session, emu *govt.Emulator) {
	buf := make([]byte, 16*1024)
	for {
		n, err := ptySess.Read(buf)
		if n > 0 {
			s.emuMu.Lock()
			emu.Write(buf[:n])
			responses := emu.TakeResponses()
			state, reported := emu.ProgressState()
			s.emuMu.Unlock()
			// Immediately answer VT/DSR/DA queries so interactive TUIs never hang on boot.
			for _, resp := range responses {
				_, _ = ptySess.Write(resp)
			}
			now := time.Now()
			shouldNotify := false
			s.mu.Lock()
			s.lastPTYOutput = now
			s.tuiReady = true
			s.oscProgress = state
			s.oscReported = reported
			if reported {
				switch state {
				case 1, 3:
					s.running = true
					if s.phase != tuiPhaseWaitingUser {
						s.phase = tuiPhaseRunning
					}
				case 0:
					if s.phase == tuiPhaseRunning {
						s.phase = tuiPhaseReady
					}
				}
			}
			if now.Sub(s.lastNotifyAt) >= 120*time.Millisecond {
				s.lastNotifyAt = now
				shouldNotify = true
			}
			s.mu.Unlock()
			if shouldNotify {
				s.notify()
			}
		}
		if err != nil {
			break
		}
	}
	waitErr := ptySess.Wait()
	exitCode := ptySess.ExitCode()
	// Capture the final TUI screen before closing the emulator so debug view
	// never loses exit diagnostics.
	finalLines := s.snapshotDebugLinesFromEmu(emu)
	s.mu.Lock()
	if s.ptySess == ptySess {
		s.ptySess = nil
		s.emu = nil
		if s.watchCancel != nil {
			s.watchCancel()
			s.watchCancel = nil
		}
		s.lastDebugLines = finalLines
		s.phase = tuiPhaseExited
		s.waitingPrompt = nil
		s.running = false
		s.tuiReady = false
		if !s.closed && exitCode != 0 && s.lastError == "" {
			if waitErr != nil {
				s.lastError = fmt.Sprintf("%s exited (%d): %v", chatProviderDisplayName(s.provider), exitCode, waitErr)
			} else {
				s.lastError = fmt.Sprintf("%s exited with code %d", chatProviderDisplayName(s.provider), exitCode)
			}
		}
	}
	s.mu.Unlock()
	s.emuMu.Lock()
	emu.Close()
	s.emuMu.Unlock()
	s.notify()
}

func (s *protocolSession) watchTranscriptLoop(ctx context.Context) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.evaluateScreenState()
			s.pollSessionTranscript()
		}
	}
}

// evaluateScreenState runs the agy-tui-inspired FSM screen classifier on every
// tick so trust/approval/choice dialogs, busy/ready transitions, and startup
// banners are handled deterministically even mid-turn.
func (s *protocolSession) evaluateScreenState() {
	s.mu.Lock()
	if s.closed || s.ptySess == nil || s.emu == nil {
		s.mu.Unlock()
		return
	}
	provider := s.provider
	oscProg := s.oscProgress
	oscRep := s.oscReported
	prevPhase := s.phase
	prevWaiting := s.waitingPrompt
	s.mu.Unlock()

	screen := s.tuiScreenText()
	st := classifyTUIScreen(provider, screen, oscProg, oscRep)
	if st.autoSkip {
		_ = s.writeRawToTUI([]byte{0x1b})
		return
	}

	var queuedToSend string
	changed := false

	s.mu.Lock()
	if st.detectedModel != "" && s.model != st.detectedModel && s.opts.model == "" {
		s.model = st.detectedModel
		changed = true
	}
	if st.detectedThinking != "" && s.thinking != st.detectedThinking && s.opts.thinking == "" {
		s.thinking = st.detectedThinking
		changed = true
	}
	switch {
	case st.waiting != nil:
		s.phase = tuiPhaseWaitingUser
		s.waitingPrompt = st.waiting
		s.statusNote = ""
		if prevPhase != tuiPhaseWaitingUser || prevWaiting == nil || prevWaiting.kind != st.waiting.kind {
			changed = true
		}
	case st.busy:
		s.phase = tuiPhaseRunning
		s.waitingPrompt = nil
		s.running = true
		if prevPhase != tuiPhaseRunning || prevWaiting != nil {
			changed = true
		}
	case st.ready:
		s.waitingPrompt = nil
		if s.phase != tuiPhaseSubmitting {
			s.phase = tuiPhaseReady
			if s.running && len(s.pendingUser) == 0 && len(s.messages) > s.turnStartCount {
				s.running = false
			}
			if s.queuedPrompt != "" {
				queuedToSend = s.queuedPrompt
				s.queuedPrompt = ""
			}
		}
		if prevPhase != s.phase || prevWaiting != nil {
			changed = true
		}
	}
	s.mu.Unlock()

	if changed {
		s.notify()
	}
	if queuedToSend != "" {
		go s.submitVerified(queuedToSend)
	}
}

func (s *protocolSession) snapshotDebugLinesFromEmu(emu *govt.Emulator) []string {
	if emu == nil {
		return nil
	}
	s.emuMu.Lock()
	snap := emu.Snapshot()
	s.emuMu.Unlock()
	lines := make([]string, 0, len(snap.RowsData))
	for _, row := range snap.RowsData {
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
		lines = append(lines, strings.TrimRight(sb.String(), " "))
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func (s *protocolSession) tuiDebugLines() ([]string, string) {
	s.mu.Lock()
	emu := s.emu
	cached := append([]string(nil), s.lastDebugLines...)
	header := fmt.Sprintf("[%s] %s", s.phase.String(), s.lastLaunchCmd)
	s.mu.Unlock()
	if emu != nil {
		if live := s.snapshotDebugLinesFromEmu(emu); len(live) > 0 {
			return live, header
		}
	}
	return cached, header
}

func splitKeySequenceSteps(seq string) [][]byte {
	var steps [][]byte
	for i := 0; i < len(seq); {
		if seq[i] == 0x1b && i+2 < len(seq) && seq[i+1] == '[' {
			steps = append(steps, []byte(seq[i:i+3]))
			i += 3
			continue
		}
		steps = append(steps, []byte{seq[i]})
		i++
	}
	return steps
}

func (s *protocolSession) respondToWaitingPrompt(keySeq string) {
	if keySeq == "" {
		return
	}
	s.mu.Lock()
	s.waitingPrompt = nil
	if s.phase == tuiPhaseWaitingUser {
		s.phase = tuiPhaseBooting
	}
	s.mu.Unlock()
	s.notify()
	go func() {
		steps := splitKeySequenceSteps(keySeq)
		for i, step := range steps {
			if i > 0 {
				time.Sleep(60 * time.Millisecond)
			}
			_ = s.writeRawToTUI(step)
		}
	}()
}

func (s *protocolSession) pollSessionTranscript() {
	s.mu.Lock()
	if s.closed || !s.active {
		s.mu.Unlock()
		return
	}
	provider := s.provider
	cwd := s.cwd
	path := s.sessionPath
	startedAt := s.startedAt
	prevMod := s.fileModTime
	prevSize := s.fileSize
	s.mu.Unlock()

	// For Codex new sessions, pin the newly created rollout file once it appears.
	if path == "" && provider == "codex" {
		if id, found := findNewCodexSessionAfter(cwd, "", startedAt); found != "" {
			s.mu.Lock()
			s.sessionID = id
			s.sessionPath = found
			s.mu.Unlock()
			path = found
		}
	}
	if path == "" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		return
	}
	if info.ModTime().Equal(prevMod) && info.Size() == prevSize {
		return
	}
	msgs, model := loadSessionHistoryMessages(provider, path)

	s.mu.Lock()
	// Preserve expanded state of tool groups across live refreshes.
	expandedTools := map[int]bool{}
	for i, m := range s.messages {
		if m.role == "tool" && m.expanded {
			expandedTools[i] = true
		}
	}
	for i := range msgs {
		if msgs[i].role == "tool" && expandedTools[i] {
			msgs[i].expanded = true
		}
	}
	prevCount := len(s.messages)
	s.messages = msgs
	s.fileModTime = info.ModTime()
	s.fileSize = info.Size()
	if model != "" {
		s.model = model
	}
	s.pendingUser = deduplicatePendingUser(s.pendingUser, msgs)
	if len(msgs) != prevCount {
		s.autoScroll = true
	}
	if s.running && len(msgs) > s.turnStartCount && msgs[len(msgs)-1].role == "assistant" && len(s.pendingUser) == 0 {
		s.running = false
	}
	s.statusNote = ""
	s.mu.Unlock()
	s.notify()
}

func deduplicatePendingUser(pending, transcript []chatMessage) []chatMessage {
	if len(pending) == 0 {
		return nil
	}
	recent := make(map[string]bool)
	start := max(0, len(transcript)-16)
	for _, m := range transcript[start:] {
		if m.role == "user" {
			recent[strings.TrimSpace(m.text)] = true
		}
	}
	out := pending[:0]
	for _, p := range pending {
		if recent[strings.TrimSpace(p.text)] {
			continue
		}
		if time.Since(p.timestamp) > 3*time.Minute {
			continue
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *protocolSession) tuiScreenText() string {
	s.mu.Lock()
	emu := s.emu
	s.mu.Unlock()
	if emu == nil {
		return ""
	}
	s.emuMu.Lock()
	if s.emu != emu {
		s.emuMu.Unlock()
		return ""
	}
	snap := emu.Snapshot()
	s.emuMu.Unlock()
	var sb strings.Builder
	for _, row := range snap.RowsData {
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
		sb.WriteByte('\n')
	}
	return sb.String()
}

func (s *protocolSession) waitForTUIReady(timeout time.Duration) tuiPhase {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		s.evaluateScreenState()
		s.mu.Lock()
		closed := s.closed
		phase := s.phase
		lastOut := s.lastPTYOutput
		s.mu.Unlock()
		if closed {
			return tuiPhaseExited
		}
		if phase == tuiPhaseWaitingUser {
			return tuiPhaseWaitingUser
		}
		if phase == tuiPhaseReady && (lastOut.IsZero() || time.Since(lastOut) >= 200*time.Millisecond) {
			return tuiPhaseReady
		}
		time.Sleep(100 * time.Millisecond)
	}
	s.mu.Lock()
	phase := s.phase
	s.mu.Unlock()
	return phase
}

func (s *protocolSession) sendPrompt(textVal string) {
	textVal = strings.TrimSpace(textVal)
	if textVal == "" {
		return
	}
	s.mu.Lock()
	if s.closed || !s.active {
		s.mu.Unlock()
		return
	}
	s.pendingUser = append(s.pendingUser, chatMessage{
		role:      "user",
		sender:    "You",
		text:      textVal,
		timestamp: time.Now(),
	})
	s.turnStartCount = len(s.messages)
	s.lastError = ""
	s.statusNote = fmt.Sprintf("Waiting for %s TUI…", chatProviderDisplayName(s.provider))
	s.running = true
	s.autoScroll = true
	s.mu.Unlock()
	s.notify()

	go s.submitVerified(textVal)
}

// submitVerified implements agy-tui's verified paste-and-submit state machine:
// 1) Wait until prompt is ready (if blocked on trust/approval, queue prompt).
// 2) Bracketed paste + 150ms settle + CR.
// 3) Verify TUI transitioned to busy/waiting or transcript grew; retry CR once
//    after 1.2s if the prompt is still sitting unsubmitted.
func (s *protocolSession) submitVerified(textVal string) {
	if err := s.ensureTUIRunning(); err != nil {
		s.setError(err.Error())
		return
	}
	phase := s.waitForTUIReady(12 * time.Second)
	if phase == tuiPhaseWaitingUser {
		// Hold the prompt until the user resolves the trust/approval dialog.
		s.mu.Lock()
		s.queuedPrompt = textVal
		s.statusNote = ""
		s.mu.Unlock()
		s.notify()
		return
	}
	if phase == tuiPhaseExited {
		s.setError(fmt.Sprintf("%s TUI exited before accepting input", chatProviderDisplayName(s.provider)))
		return
	}

	s.mu.Lock()
	s.phase = tuiPhaseSubmitting
	s.statusNote = ""
	beforeSize := s.fileSize
	s.mu.Unlock()
	s.notify()

	paste := "\x1b[200~" + textVal + "\x1b[201~"
	if err := s.writeRawToTUI([]byte(paste)); err != nil {
		s.setError(err.Error())
		return
	}
	time.Sleep(150 * time.Millisecond)
	if err := s.writeRawToTUI([]byte("\r")); err != nil {
		s.setError(err.Error())
		return
	}

	// Verify submission within 4s; retry CR once at ~1.2s if still idle at prompt.
	retriedCR := false
	deadline := time.Now().Add(4 * time.Second)
	start := time.Now()
	for time.Now().Before(deadline) {
		s.evaluateScreenState()
		s.pollSessionTranscript()
		s.mu.Lock()
		p := s.phase
		sz := s.fileSize
		pendingLeft := len(s.pendingUser)
		closed := s.closed
		s.mu.Unlock()
		if closed {
			return
		}
		if p == tuiPhaseRunning || p == tuiPhaseWaitingUser || sz > beforeSize || pendingLeft == 0 {
			s.mu.Lock()
			if s.phase == tuiPhaseSubmitting {
				s.phase = tuiPhaseRunning
			}
			s.mu.Unlock()
			return
		}
		if !retriedCR && time.Since(start) >= 1200*time.Millisecond {
			retriedCR = true
			_ = s.writeRawToTUI([]byte("\r"))
		}
		time.Sleep(120 * time.Millisecond)
	}
	s.mu.Lock()
	if s.phase == tuiPhaseSubmitting {
		s.phase = tuiPhaseRunning
	}
	s.mu.Unlock()
}

func (s *protocolSession) writeRawToTUI(data []byte) error {
	s.mu.Lock()
	ptySess := s.ptySess
	s.mu.Unlock()
	if ptySess == nil {
		return fmt.Errorf("TUI session is not running")
	}
	_, err := ptySess.Write(data)
	return err
}

func (s *protocolSession) setError(msg string) {
	s.mu.Lock()
	s.lastError = msg
	s.statusNote = ""
	s.running = false
	s.autoScroll = true
	s.mu.Unlock()
	s.notify()
}

func (s *protocolSession) stopTurn() {
	s.mu.Lock()
	ptySess := s.ptySess
	s.running = false
	s.mu.Unlock()
	if ptySess != nil {
		_, _ = ptySess.Write([]byte{0x1b}) // Escape
		time.Sleep(40 * time.Millisecond)
		_, _ = ptySess.Write([]byte{0x03}) // Ctrl+C
	}
	s.notify()
}

func (s *protocolSession) restartTUIProcess() {
	s.stopTUIProcess()
}

func (s *protocolSession) stopTUIProcess() {
	s.mu.Lock()
	ptySess := s.ptySess
	cancel := s.watchCancel
	s.ptySess = nil
	s.watchCancel = nil
	s.running = false
	s.tuiReady = false
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if ptySess != nil {
		_ = ptySess.Kill()
		_ = ptySess.Close()
	}
}

func (s *protocolSession) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.stopTUIProcess()
}

func summarizeToolArgs(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	for _, key := range []string{"command", "cmd", "path", "file_path", "pattern", "query", "url"} {
		if v, ok := m[key].(string); ok && strings.TrimSpace(v) != "" {
			v = strings.TrimSpace(strings.ReplaceAll(v, "\n", " "))
			if len([]rune(v)) > 72 {
				v = string([]rune(v)[:72]) + "…"
			}
			return v
		}
	}
	return ""
}

func extractToolResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var obj struct {
		Content json.RawMessage `json:"content"`
		Text    string          `json:"text"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		if obj.Text != "" {
			return strings.TrimSpace(obj.Text)
		}
		if len(obj.Content) > 0 {
			return extractToolResultText(obj.Content)
		}
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var parts []string
		for _, b := range blocks {
			if strings.TrimSpace(b.Text) != "" {
				parts = append(parts, strings.TrimSpace(b.Text))
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func truncateToolOutput(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) > 8 {
		lines = append(lines[:8], "…")
	}
	s = strings.Join(lines, "\n")
	runes := []rune(s)
	if len(runes) > maxRunes {
		s = string(runes[:maxRunes]) + "…"
	}
	return s
}

func summarizeToolEntries(entries []chatToolCall) string {
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.name
	}
	return summarizeToolCalls(names)
}

func summarizeToolCalls(names []string) string {
	var cmds, reads, edits, searches, other int
	for _, raw := range names {
		low := strings.ToLower(raw)
		switch {
		case strings.Contains(low, "bash") || strings.Contains(low, "shell") || strings.Contains(low, "exec") || strings.Contains(low, "command") || strings.Contains(low, "run"):
			cmds++
		case strings.Contains(low, "read") || strings.Contains(low, "view"):
			reads++
		case strings.Contains(low, "edit") || strings.Contains(low, "write") || strings.Contains(low, "patch") || strings.Contains(low, "file_change"):
			edits++
		case strings.Contains(low, "grep") || strings.Contains(low, "find") || strings.Contains(low, "glob") || strings.Contains(low, "search"):
			searches++
		default:
			other++
		}
	}
	var parts []string
	if cmds > 0 {
		if cmds == 1 {
			parts = append(parts, "Ran 1 command")
		} else {
			parts = append(parts, fmt.Sprintf("Ran %d commands", cmds))
		}
	}
	if reads > 0 {
		if reads == 1 {
			parts = append(parts, "Read 1 file")
		} else {
			parts = append(parts, fmt.Sprintf("Read %d files", reads))
		}
	}
	if edits > 0 {
		if edits == 1 {
			parts = append(parts, "Edited 1 file")
		} else {
			parts = append(parts, fmt.Sprintf("Edited %d files", edits))
		}
	}
	if searches > 0 {
		if searches == 1 {
			parts = append(parts, "Searched codebase")
		} else {
			parts = append(parts, fmt.Sprintf("Ran %d searches", searches))
		}
	}
	if other > 0 {
		if other == 1 {
			parts = append(parts, "Used 1 tool")
		} else {
			parts = append(parts, fmt.Sprintf("Used %d tools", other))
		}
	}
	if len(parts) == 0 {
		return "Tool activity"
	}
	return strings.Join(parts, ", ")
}
