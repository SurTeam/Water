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
	"unicode/utf8"

	"github.com/SurTeam/Water/internal/goconfig"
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
	if preferred == "" {
		preferred = "pi"
	}
	if _, err := resolveAgentBinary(preferred); err == nil {
		return preferred
	}
	for _, p := range chatProtocolProviders {
		if _, err := resolveAgentBinary(p); err == nil {
			return p
		}
	}
	return preferred
}

func detectAvailableProviderWithAvailability(preferred string, avail map[string]bool) string {
	if preferred == "" {
		preferred = "pi"
	}
	if len(avail) == 0 {
		return detectAvailableProvider(preferred)
	}
	if avail[preferred] {
		return preferred
	}
	for _, p := range chatProtocolProviders {
		if avail[p] {
			return p
		}
	}
	return preferred
}

func probeLocalProviders() map[string]bool {
	avail := make(map[string]bool, len(chatProtocolProviders))
	for _, p := range chatProtocolProviders {
		_, err := resolveAgentBinary(p)
		avail[p] = err == nil
	}
	return avail
}

func (c *WorkspaceClient) SetProviderAvailability(avail map[string]bool) {
	if c == nil {
		return
	}
	cp := make(map[string]bool, len(avail))
	for k, v := range avail {
		cp[k] = v
	}
	c.mu.Lock()
	c.providerAvailability = cp
	c.providerProbeStarted = true
	c.mu.Unlock()
}

func (c *WorkspaceClient) ProviderAvailabilityMap() map[string]bool {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.providerAvailability == nil {
		return nil
	}
	cp := make(map[string]bool, len(c.providerAvailability))
	for k, v := range c.providerAvailability {
		cp[k] = v
	}
	return cp
}

func (c *WorkspaceClient) ProviderAvailable(provider string) bool {
	if c == nil || provider == "" {
		return false
	}
	c.mu.RLock()
	avail := c.providerAvailability
	c.mu.RUnlock()
	if avail == nil {
		return true
	}
	ok, known := avail[provider]
	if !known {
		return true
	}
	return ok
}

// EnsureProviderAvailability probes the target server once per connection for
// installed agent CLIs (claude/pi/codex), falling back to local PATH probing
// when running offline or against an older local server.
func (c *WorkspaceClient) EnsureProviderAvailability(onUpdate func()) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.providerProbeStarted {
		c.mu.Unlock()
		return
	}
	c.providerProbeStarted = true
	sess := c.session
	c.mu.Unlock()

	if sess == nil {
		return
	}
	go func() {
		var resp struct {
			Available map[string]bool `json:"available"`
		}
		err := sess.Dispatch(map[string]any{
			"type":      "agents.probe_providers",
			"providers": chatProtocolProviders,
		}, &resp)
		if err == nil && len(resp.Available) > 0 {
			c.SetProviderAvailability(resp.Available)
			if onUpdate != nil {
				onUpdate()
			}
			return
		}
		// Fallback to local probe only for local connections (older server binary).
		c.connectionMu.RLock()
		isRemote := c.remoteDestination != ""
		c.connectionMu.RUnlock()
		if !isRemote {
			c.SetProviderAvailability(probeLocalProviders())
			if onUpdate != nil {
				onUpdate()
			}
		}
	}()
}

// protocolSession drives Claude Code, Pi, and Codex uniformly by running each
// Agent's real interactive TUI inside a Water-managed PTY (gopty + govt) and
// rendering its exact bound session transcript into Water's structured chat UI.
type protocolSession struct {
	mu              sync.Mutex
	startMu         sync.Mutex
	id              uuid.UUID
	workspaceID     uuid.UUID
	provider        string
	cwd             string
	onChange        func()
	onExit          func(exitCode int, userRequested bool)
	exitRequested   bool
	ptySess         *gopty.Session
	ptyCols         int
	ptyRows         int
	emuMu           sync.Mutex
	emu             *govt.Emulator
	termClient      *terminalClient
	tabVisible      bool
	tuiInputBuf     []rune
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
		id:         uuid.New(),
		provider:   provider,
		cwd:        cwd,
		onChange:   onChange,
		ptyCols:    120,
		ptyRows:    40,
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
	cols, rows := s.ptyCols, s.ptyRows
	if cols < 20 {
		cols = 120
	}
	if rows < 5 {
		rows = 40
	}
	s.lastLaunchCmd = s.provider + " " + strings.Join(args, " ")
	s.mu.Unlock()

	cmd := exec.Command(bin, args...)
	if cwd != "" {
		if info, err := os.Stat(cwd); err == nil && info.IsDir() {
			cmd.Dir = cwd
		}
	}
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor")
	ptySess, err := gopty.Start(cmd, &gopty.Size{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		s.setError(err.Error())
		return err
	}
	emu := govt.New(cols, rows, 2000)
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
	s.ptyCols = cols
	s.ptyRows = rows
	tc := s.termClient
	s.watchCancel = cancel
	s.phase = tuiPhaseBooting
	s.waitingPrompt = nil
	s.tuiReady = false
	s.lastPTYOutput = time.Time{}
	s.lastError = ""
	s.mu.Unlock()

	if tc != nil {
		s.emuMu.Lock()
		snap := emu.FrameSnapshot()
		s.emuMu.Unlock()
		tc.mu.Lock()
		tc.emu = emu
		tc.cols = cols
		tc.rows = rows
		tc.snapshot = snap
		tc.mu.Unlock()
	}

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
			var frameSnap govt.Snapshot
			hasSnap := false
			s.mu.Lock()
			tc := s.termClient
			tabVis := s.tabVisible
			s.mu.Unlock()
			if tc != nil {
				frameSnap = emu.FrameSnapshot()
				hasSnap = true
			}
			s.emuMu.Unlock()
			if tc != nil && hasSnap {
				tc.mu.Lock()
				tc.emu = emu
				tc.snapshot = frameSnap
				tc.mu.Unlock()
			}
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
			minInterval := 120 * time.Millisecond
			if tabVis {
				minInterval = 16 * time.Millisecond
			}
			if now.Sub(s.lastNotifyAt) >= minInterval {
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
	var tc *terminalClient
	var exitCb func(exitCode int, userRequested bool)
	shouldFireExit := false
	userRequested := false
	if s.ptySess == ptySess {
		s.ptySess = nil
		s.emu = nil
		tc = s.termClient
		if s.watchCancel != nil {
			s.watchCancel()
			s.watchCancel = nil
		}
		s.lastDebugLines = finalLines
		s.phase = tuiPhaseExited
		s.waitingPrompt = nil
		s.running = false
		s.tuiReady = false
		userRequested = s.exitRequested
		if !s.closed && (exitCode == 0 || userRequested) {
			shouldFireExit = true
			exitCb = s.onExit
		} else if !s.closed && exitCode != 0 && s.lastError == "" {
			if waitErr != nil {
				s.lastError = fmt.Sprintf("%s exited (%d): %v", chatProviderDisplayName(s.provider), exitCode, waitErr)
			} else {
				s.lastError = fmt.Sprintf("%s exited with code %d", chatProviderDisplayName(s.provider), exitCode)
			}
		}
	}
	s.mu.Unlock()
	if tc != nil {
		tc.mu.Lock()
		if tc.emu == emu {
			tc.emu = nil
		}
		tc.mu.Unlock()
	}
	s.emuMu.Lock()
	emu.Close()
	s.emuMu.Unlock()
	if shouldFireExit && exitCb != nil {
		exitCb(exitCode, userRequested)
		return
	}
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

func (s *protocolSession) setTabVisible(visible bool) {
	s.mu.Lock()
	s.tabVisible = visible
	s.mu.Unlock()
	s.notify()
}

func (s *protocolSession) isTabVisible() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tabVisible
}

func (s *protocolSession) tabTitle() string {
	s.mu.Lock()
	prov := s.provider
	model := s.model
	s.mu.Unlock()
	title := chatProviderDisplayName(prov)
	if model != "" {
		if idx := strings.LastIndex(model, "/"); idx >= 0 && idx+1 < len(model) {
			model = model[idx+1:]
		}
		title += " · " + model
	}
	return title
}

// ensureTermClient lazily builds an interactive terminalClient backed directly
// by this managed TUI's gopty.Session and govt.Emulator so it can render as a
// native interactive tab inside the workspace.
func (s *protocolSession) ensureTermClient(cfg goconfig.AppConfig) *terminalClient {
	s.mu.Lock()
	if s.termClient != nil {
		tc := s.termClient
		s.mu.Unlock()
		return tc
	}
	emu := s.emu
	cols, rows := s.ptyCols, s.ptyRows
	if cols < 20 {
		cols = 120
	}
	if rows < 5 {
		rows = 40
	}
	tc := &terminalClient{
		id:         s.id,
		emu:        emu,
		cols:       cols,
		rows:       rows,
		view:       NewTerminalView(),
		echoSignal: make(chan struct{}, 1),
	}
	tc.input = &TerminalInput{
		BracketedPaste:        cfg.Features.BracketedPaste,
		Hyperlinks:            cfg.Terminal.Hyperlinks,
		HyperlinkCommandClick: cfg.Terminal.HyperlinkCommandClick,
		OnInput: func(data []byte) {
			s.writeUserInputToTUI(data)
		},
		OnMouse: func(ev govt.MouseEvent) bool {
			s.mu.Lock()
			curEmu := s.emu
			ptySess := s.ptySess
			s.mu.Unlock()
			if curEmu == nil || ptySess == nil {
				return false
			}
			s.emuMu.Lock()
			if s.emu != curEmu {
				s.emuMu.Unlock()
				return false
			}
			accepted := curEmu.Mouse(ev)
			responses := curEmu.TakeResponses()
			s.emuMu.Unlock()
			if accepted {
				tc.mu.Lock()
				tc.selection = Selection{}
				tc.mu.Unlock()
				for _, resp := range responses {
					_, _ = ptySess.Write(resp)
				}
			}
			return accepted
		},
		OnScroll: func(lines int) {
			s.mu.Lock()
			curEmu := s.emu
			s.mu.Unlock()
			if curEmu == nil {
				return
			}
			s.emuMu.Lock()
			if s.emu != curEmu {
				s.emuMu.Unlock()
				return
			}
			curEmu.Scroll(lines)
			snap := curEmu.FrameSnapshot()
			s.emuMu.Unlock()
			tc.mu.Lock()
			tc.snapshot = snap
			tc.mu.Unlock()
			s.notify()
		},
		OnSelectionBoundaryStart: func(col, row int, extend bool) {
			tc.mu.Lock()
			absoluteRow := tc.snapshot.YDisp + row
			if extend && !tc.selection.empty() {
				tc.selection.FocusCol = col
				tc.selection.FocusRow = absoluteRow
			} else {
				tc.selection = Selection{
					AnchorCol:  col,
					AnchorRow:  absoluteRow,
					FocusCol:   col,
					FocusRow:   absoluteRow,
					Active:     true,
					Absolute:   true,
					Boundaries: true,
				}
			}
			tc.mu.Unlock()
			s.notify()
		},
		OnSelectionStart: func(col, row, clickCount int) {
			tc.mu.Lock()
			absoluteRow := tc.snapshot.YDisp + row
			tc.selection = Selection{
				AnchorCol: col,
				AnchorRow: absoluteRow,
				FocusCol:  col,
				FocusRow:  absoluteRow,
				Active:    true,
				Absolute:  true,
			}
			tc.mu.Unlock()
			s.notify()
		},
		OnSelectionMove: func(col, row int) {
			tc.mu.Lock()
			if tc.selection.Active {
				tc.selection.FocusCol = col
				tc.selection.FocusRow = tc.snapshot.YDisp + row
			}
			tc.mu.Unlock()
			s.notify()
		},
		OnSelectionEnd: func(col, row int) {
			tc.mu.Lock()
			if tc.selection.Active {
				tc.selection.FocusCol = col
				tc.selection.FocusRow = tc.snapshot.YDisp + row
			}
			tc.mu.Unlock()
			s.notify()
		},
		OnCopy: func() string {
			tc.mu.RLock()
			sel := tc.selection
			tc.mu.RUnlock()
			if sel.empty() {
				return ""
			}
			s.mu.Lock()
			curEmu := s.emu
			s.mu.Unlock()
			if curEmu == nil {
				return ""
			}
			s.emuMu.Lock()
			defer s.emuMu.Unlock()
			if s.emu != curEmu {
				return ""
			}
			startCol, startRow, endCol, endRow := sel.normalized()
			return curEmu.SelectionText(startRow, startCol, endRow, endCol)
		},
	}
	s.termClient = tc
	s.mu.Unlock()

	if emu != nil {
		s.emuMu.Lock()
		if s.emu == emu {
			snap := emu.FrameSnapshot()
			tc.mu.Lock()
			tc.snapshot = snap
			tc.mu.Unlock()
		}
		s.emuMu.Unlock()
	}
	return tc
}

func (s *protocolSession) resizePTY(cols, rows int) {
	if cols < 20 {
		cols = 20
	}
	if rows < 5 {
		rows = 5
	}
	s.mu.Lock()
	if s.ptyCols == cols && s.ptyRows == rows {
		s.mu.Unlock()
		return
	}
	s.ptyCols = cols
	s.ptyRows = rows
	emu := s.emu
	ptySess := s.ptySess
	tc := s.termClient
	s.mu.Unlock()

	if emu != nil {
		s.emuMu.Lock()
		if s.emu == emu {
			emu.Resize(cols, rows)
			snap := emu.FrameSnapshot()
			if tc != nil {
				tc.mu.Lock()
				tc.cols = cols
				tc.rows = rows
				tc.snapshot = snap
				tc.mu.Unlock()
			}
		}
		s.emuMu.Unlock()
	}
	if ptySess != nil {
		_ = ptySess.Resize(&gopty.Size{Cols: uint16(cols), Rows: uint16(rows)})
	}
}

// writeUserInputToTUI handles interactive user input typed or pasted inside the
// workspace's special Agent PTY tab, forwarding bytes to the live PTY while
// recognizing submitted user prompts so they appear immediately in the Agent
// message feed (bidirectional sync).
func (s *protocolSession) writeUserInputToTUI(data []byte) {
	if len(data) == 0 {
		return
	}
	// Check whether this input chunk submits a prompt (plain CR without Shift/Alt modifier).
	submits, beforeCR, afterCR := splitTUISubmitChunk(data)

	if len(beforeCR) > 0 {
		s.mu.Lock()
		s.trackTUIInputBytesLocked(beforeCR)
		s.mu.Unlock()
	}

	if submits {
		s.mu.Lock()
		provider := s.provider
		phase := s.phase
		waiting := s.waitingPrompt
		bufText := strings.TrimSpace(string(s.tuiInputBuf))
		s.tuiInputBuf = nil
		s.mu.Unlock()

		// Only capture as a user chat message when not answering a TUI trust/approval dialog.
		if phase != tuiPhaseWaitingUser && waiting == nil {
			screen := s.tuiScreenText()
			submitted := extractTUIPromptText(provider, screen)
			if submitted == "" {
				submitted = bufText
			}
			submitted = strings.TrimSpace(submitted)
			if isAgentExitCommand(submitted) || isAgentExitCommand(bufText) {
				s.mu.Lock()
				s.exitRequested = true
				s.mu.Unlock()
			} else if submitted != "" && !strings.HasPrefix(submitted, "/") {
				s.recordTUIUserMessage(submitted)
			}
		}
	}

	if len(afterCR) > 0 {
		s.mu.Lock()
		s.trackTUIInputBytesLocked(afterCR)
		s.mu.Unlock()
	}

	_ = s.writeRawToTUI(data)
}

func (s *protocolSession) recordTUIUserMessage(textVal string) {
	textVal = strings.TrimSpace(textVal)
	if textVal == "" {
		return
	}
	s.mu.Lock()
	// Avoid duplicating if the exact same message was just recorded.
	if n := len(s.pendingUser); n > 0 && strings.TrimSpace(s.pendingUser[n-1].text) == textVal {
		s.mu.Unlock()
		return
	}
	s.active = true
	s.pendingUser = append(s.pendingUser, chatMessage{
		role:      "user",
		sender:    "You",
		text:      textVal,
		timestamp: time.Now(),
	})
	s.turnStartCount = len(s.messages)
	s.running = true
	s.lastError = ""
	s.autoScroll = true
	s.mu.Unlock()
	s.notify()
}

// splitTUISubmitChunk detects a plain Enter (\r) submission in raw terminal
// input bytes, ignoring bracketed-paste payloads and modified Enter sequences
// (e.g. Shift+Enter / Alt+Enter / Kitty CSI u).
func splitTUISubmitChunk(data []byte) (submits bool, before, after []byte) {
	str := string(data)
	// Bracketed paste chunk: never treat internal CR/LF as submit.
	if strings.Contains(str, "\x1b[200~") || strings.Contains(str, "\x1b[201~") {
		return false, data, nil
	}
	// Alt+Enter (\x1b\r) or Kitty modified Enter (\x1b[13;...u): newline, not submit.
	if str == "\x1b\r" || (strings.HasPrefix(str, "\x1b[13;") && strings.HasSuffix(str, "u")) {
		return false, data, nil
	}
	idx := strings.IndexByte(str, '\r')
	if idx < 0 {
		return false, data, nil
	}
	return true, data[:idx], data[idx+1:]
}

func (s *protocolSession) trackTUIInputBytesLocked(data []byte) {
	// Strip bracketed-paste markers while retaining pasted text.
	cleaned := strings.ReplaceAll(string(data), "\x1b[200~", "")
	cleaned = strings.ReplaceAll(cleaned, "\x1b[201~", "")
	b := []byte(cleaned)
	for i := 0; i < len(b); {
		c := b[i]
		if c == 0x1b {
			// Skip ANSI CSI / SS3 / Alt-char escape sequence.
			if i+1 < len(b) && b[i+1] == '[' {
				j := i + 2
				for j < len(b) && (b[j] < 0x40 || b[j] > 0x7e) {
					j++
				}
				if j < len(b) {
					j++
				}
				i = j
				continue
			}
			if i+1 < len(b) && b[i+1] == 'O' {
				i += min(3, len(b)-i)
				continue
			}
			if i+1 < len(b) && (b[i+1] == '\r' || b[i+1] == '\n') {
				s.tuiInputBuf = append(s.tuiInputBuf, '\n')
				i += 2
				continue
			}
			i += min(2, len(b)-i)
			continue
		}
		switch c {
		case 0x7f, 0x08: // Backspace
			if len(s.tuiInputBuf) > 0 {
				s.tuiInputBuf = s.tuiInputBuf[:len(s.tuiInputBuf)-1]
			}
			i++
		case 0x15, 0x03: // Ctrl+U / Ctrl+C
			s.tuiInputBuf = nil
			i++
		case 0x17: // Ctrl+W (delete previous word)
			for len(s.tuiInputBuf) > 0 && s.tuiInputBuf[len(s.tuiInputBuf)-1] == ' ' {
				s.tuiInputBuf = s.tuiInputBuf[:len(s.tuiInputBuf)-1]
			}
			for len(s.tuiInputBuf) > 0 && s.tuiInputBuf[len(s.tuiInputBuf)-1] != ' ' {
				s.tuiInputBuf = s.tuiInputBuf[:len(s.tuiInputBuf)-1]
			}
			i++
		case '\n':
			s.tuiInputBuf = append(s.tuiInputBuf, '\n')
			i++
		case '\r':
			i++
		default:
			if c < 0x20 {
				i++
				continue
			}
			r, size := utf8.DecodeRune(b[i:])
			if r != utf8.RuneError || size == 1 {
				s.tuiInputBuf = append(s.tuiInputBuf, r)
			}
			i += size
		}
	}
	// Bound buffer size.
	if len(s.tuiInputBuf) > 8192 {
		s.tuiInputBuf = s.tuiInputBuf[len(s.tuiInputBuf)-8192:]
	}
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

func isAgentExitCommand(textVal string) bool {
	cmd := strings.ToLower(strings.TrimSpace(textVal))
	return cmd == "/exit" || cmd == "/quit"
}

// requestExit gracefully exits the managed Agent TUI (sending /exit when a PTY
// is live, with a bounded fallback if the process does not terminate promptly)
// and invokes onExit to remove the session from the sidebar and workspace tabs.
func (s *protocolSession) requestExit() {
	s.mu.Lock()
	s.exitRequested = true
	ptySess := s.ptySess
	onExit := s.onExit
	s.mu.Unlock()

	if ptySess == nil {
		s.close()
		if onExit != nil {
			onExit(0, true)
		}
		return
	}

	_ = s.writeRawToTUI([]byte("\x1b[200~/exit\x1b[201~"))
	time.Sleep(80 * time.Millisecond)
	_ = s.writeRawToTUI([]byte("\r"))

	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		done := s.closed || s.ptySess == nil
		s.mu.Unlock()
		if done {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.close()
	if onExit != nil {
		onExit(0, true)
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
