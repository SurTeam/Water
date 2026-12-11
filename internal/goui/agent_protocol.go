package goui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

var chatProtocolProviders = []string{"claude", "pi", "codex"}

var (
	claudeModels          = []string{"", "sonnet", "opus", "haiku"}
	claudeEfforts         = []string{"", "low", "medium", "high"}
	claudePermissionModes = []string{"default", "plan", "acceptEdits", "bypassPermissions"}

	codexModels    = []string{"", "gpt-5.3-codex", "gpt-5.4", "o3"}
	codexReasoning = []string{"", "low", "medium", "high", "xhigh"}
	codexSandboxes = []string{"workspace-write", "read-only", "danger-full-access"}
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

func detectAvailableProvider(preferred string) string {
	if preferred != "" {
		if _, err := exec.LookPath(preferred); err == nil {
			return preferred
		}
	}
	for _, p := range chatProtocolProviders {
		if _, err := exec.LookPath(p); err == nil {
			return p
		}
	}
	if preferred != "" {
		return preferred
	}
	return "claude"
}

type protocolSession struct {
	mu           sync.Mutex
	provider     string
	cwd          string
	onChange     func()
	cmd          *exec.Cmd
	stdin        io.WriteCloser
	cancel       context.CancelFunc
	turnCancel   context.CancelFunc
	opts            chatSessionOptions
	active          bool
	sessionID       string
	sessionPath     string
	model           string
	thinking        string
	availableModels []piModelOption
	running         bool
	lastError    string
	statusNote   string
	stderrTail   string
	messages     []chatMessage
	streamingIdx int
	toolGroupIdx int
	reqSeq       int
	autoScroll   bool
	closed       bool
}

func newProtocolSession(provider, cwd string, onChange func()) *protocolSession {
	return &protocolSession{
		provider:     provider,
		cwd:          cwd,
		onChange:     onChange,
		opts:         defaultOptionsForProvider(provider),
		streamingIdx: -1,
		toolGroupIdx: -1,
		autoScroll:   true,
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
	msgs := make([]chatMessage, len(s.messages))
	for i, m := range s.messages {
		if len(m.tools) > 0 {
			m.tools = append([]chatToolCall(nil), m.tools...)
		}
		msgs[i] = m
	}
	snap := protocolSnapshot{
		messages:        msgs,
		opts:            s.opts,
		active:          s.active,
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

func (s *protocolSession) toggleToolExpanded(msgIdx int) {
	s.mu.Lock()
	if msgIdx >= 0 && msgIdx < len(s.messages) && s.messages[msgIdx].role == "tool" {
		s.messages[msgIdx].expanded = !s.messages[msgIdx].expanded
	}
	s.mu.Unlock()
	s.notify()
}

func (s *protocolSession) finalizeStreamingLocked() {
	if s.streamingIdx >= 0 && s.streamingIdx < len(s.messages) && s.messages[s.streamingIdx].role == "assistant" {
		trimmed := strings.TrimRight(s.messages[s.streamingIdx].text, " \t\r\n")
		if trimmed == "" {
			s.messages = append(s.messages[:s.streamingIdx], s.messages[s.streamingIdx+1:]...)
			if s.toolGroupIdx > s.streamingIdx {
				s.toolGroupIdx--
			}
		} else {
			s.messages[s.streamingIdx].text = trimmed
		}
	}
	s.streamingIdx = -1
}

func (s *protocolSession) closeToolGroupLocked() {
	if s.toolGroupIdx >= 0 && s.toolGroupIdx < len(s.messages) {
		m := &s.messages[s.toolGroupIdx]
		for i := range m.tools {
			m.tools[i].done = true
		}
	}
	s.toolGroupIdx = -1
}

func (s *protocolSession) recordToolStartLocked(id, name, summary string) {
	if name == "" {
		return
	}
	s.finalizeStreamingLocked()
	if s.toolGroupIdx < 0 || s.toolGroupIdx >= len(s.messages) || s.messages[s.toolGroupIdx].role != "tool" {
		s.messages = append(s.messages, chatMessage{
			role:      "tool",
			sender:    "Tools",
			timestamp: time.Now(),
		})
		s.toolGroupIdx = len(s.messages) - 1
	}
	m := &s.messages[s.toolGroupIdx]
	// Update existing tool entry if same ID already exists.
	if id != "" {
		for i := range m.tools {
			if m.tools[i].id == id {
				if summary != "" {
					m.tools[i].summary = summary
				}
				m.text = summarizeToolEntries(m.tools)
				s.autoScroll = true
				return
			}
		}
	}
	m.tools = append(m.tools, chatToolCall{
		id:      id,
		name:    name,
		summary: summary,
	})
	m.text = summarizeToolEntries(m.tools)
	s.autoScroll = true
}

func (s *protocolSession) recordToolEndLocked(id, name, output string, isError bool) {
	output = truncateToolOutput(output, 600)
	// Search backwards through recent tool groups for matching ID (or last unfinished tool of same name).
	for mi := len(s.messages) - 1; mi >= 0; mi-- {
		if s.messages[mi].role != "tool" {
			continue
		}
		m := &s.messages[mi]
		for ti := len(m.tools) - 1; ti >= 0; ti-- {
			tc := &m.tools[ti]
			if (id != "" && tc.id == id) || (id == "" && !tc.done && (name == "" || tc.name == name)) {
				tc.done = true
				tc.isError = isError
				if output != "" {
					tc.output = output
				}
				m.text = summarizeToolEntries(m.tools)
				s.autoScroll = true
				return
			}
		}
	}
}

func (s *protocolSession) appendAssistantDeltaLocked(delta string) {
	if delta == "" {
		return
	}
	if s.streamingIdx >= 0 && s.streamingIdx < len(s.messages) && s.messages[s.streamingIdx].role == "assistant" {
		s.messages[s.streamingIdx].text += delta
		s.autoScroll = true
		return
	}
	delta = strings.TrimLeft(delta, "\r\n")
	if strings.TrimSpace(delta) == "" {
		return
	}
	s.closeToolGroupLocked()
	s.messages = append(s.messages, chatMessage{
		role:      "assistant",
		sender:    chatProviderDisplayName(s.provider),
		text:      delta,
		timestamp: time.Now(),
	})
	s.streamingIdx = len(s.messages) - 1
	s.autoScroll = true
}

func (s *protocolSession) setAssistantFinalLocked(fullText string) {
	fullText = strings.TrimSpace(fullText)
	if fullText == "" {
		return
	}
	s.closeToolGroupLocked()
	if s.streamingIdx >= 0 && s.streamingIdx < len(s.messages) && s.messages[s.streamingIdx].role == "assistant" {
		s.messages[s.streamingIdx].text = fullText
		s.autoScroll = true
		return
	}
	s.messages = append(s.messages, chatMessage{
		role:      "assistant",
		sender:    chatProviderDisplayName(s.provider),
		text:      fullText,
		timestamp: time.Now(),
	})
	s.streamingIdx = len(s.messages) - 1
	s.autoScroll = true
}

// applyOption handles a user click on a provider-specific native protocol option.
func (s *protocolSession) applyOption(key string) {
	s.mu.Lock()
	provider := s.provider
	switch provider {
	case "pi":
		switch key {
		case "model":
			s.mu.Unlock()
			go s.sendPiRPCCommand(map[string]any{"type": "cycle_model"})
			return
		case "thinking":
			s.mu.Unlock()
			go s.sendPiRPCCommand(map[string]any{"type": "cycle_thinking_level"})
			return
		case "compact":
			s.statusNote = "Compacting…"
			s.mu.Unlock()
			s.notify()
			go s.sendPiRPCCommand(map[string]any{"type": "compact"})
			return
		case "resume":
			s.opts.resumeLast = !s.opts.resumeLast
			s.mu.Unlock()
			s.restartPersistentProcess()
			s.notify()
			return
		}
	case "claude":
		switch key {
		case "model":
			s.opts.model = cycleStringOption(claudeModels, s.opts.model)
			s.mu.Unlock()
			s.restartPersistentProcess()
			s.notify()
			return
		case "thinking":
			s.opts.thinking = cycleStringOption(claudeEfforts, s.opts.thinking)
			s.mu.Unlock()
			s.restartPersistentProcess()
			s.notify()
			return
		case "permission":
			s.opts.permissionMode = cycleStringOption(claudePermissionModes, s.opts.permissionMode)
			s.mu.Unlock()
			s.restartPersistentProcess()
			s.notify()
			return
		case "resume":
			s.opts.resumeLast = !s.opts.resumeLast
			s.mu.Unlock()
			s.restartPersistentProcess()
			s.notify()
			return
		}
	case "codex":
		switch key {
		case "model":
			s.opts.model = cycleStringOption(codexModels, s.opts.model)
		case "thinking":
			s.opts.thinking = cycleStringOption(codexReasoning, s.opts.thinking)
		case "sandbox":
			s.opts.sandbox = cycleStringOption(codexSandboxes, s.opts.sandbox)
		case "resume":
			s.opts.resumeLast = !s.opts.resumeLast
		}
	}
	s.mu.Unlock()
	s.notify()
}

func (s *protocolSession) restartPersistentProcess() {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return
	}
	stdin := s.stdin
	cancel := s.cancel
	cmd := s.cmd
	s.stdin = nil
	s.cancel = nil
	s.cmd = nil
	s.mu.Unlock()
	if stdin != nil {
		_ = stdin.Close()
	}
	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Signal(os.Interrupt)
	}
}

// setOptionValue applies an explicit value picked from a dropdown menu.
func (s *protocolSession) setOptionValue(key, value string) {
	s.mu.Lock()
	provider := s.provider
	switch provider {
	case "pi":
		switch key {
		case "model":
			parts := strings.SplitN(value, "|", 2)
			if len(parts) == 2 {
				s.model = parts[1]
				s.mu.Unlock()
				go s.sendPiRPCCommand(map[string]any{"type": "set_model", "provider": parts[0], "modelId": parts[1]})
				s.notify()
				return
			}
			s.mu.Unlock()
			go s.sendPiRPCCommand(map[string]any{"type": "cycle_model"})
			return
		case "thinking":
			s.thinking = value
			s.mu.Unlock()
			go s.sendPiRPCCommand(map[string]any{"type": "set_thinking_level", "level": value})
			s.notify()
			return
		case "compact":
			s.statusNote = "Compacting…"
			s.mu.Unlock()
			s.notify()
			go s.sendPiRPCCommand(map[string]any{"type": "compact"})
			return
		}
	case "claude":
		switch key {
		case "model":
			s.opts.model = value
			s.mu.Unlock()
			s.restartPersistentProcess()
			s.notify()
			return
		case "thinking":
			s.opts.thinking = value
			s.mu.Unlock()
			s.restartPersistentProcess()
			s.notify()
			return
		case "permission":
			s.opts.permissionMode = value
			s.mu.Unlock()
			s.restartPersistentProcess()
			s.notify()
			return
		}
	case "codex":
		switch key {
		case "model":
			s.opts.model = value
		case "thinking":
			s.opts.thinking = value
		case "sandbox":
			s.opts.sandbox = value
		}
	}
	s.mu.Unlock()
	s.notify()
}

func (s *protocolSession) isActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

func (s *protocolSession) startNewSession() {
	s.mu.Lock()
	s.active = true
	s.messages = nil
	s.sessionID = ""
	s.sessionPath = ""
	s.opts.resumeLast = false
	s.lastError = ""
	s.statusNote = ""
	s.streamingIdx = -1
	s.toolGroupIdx = -1
	s.autoScroll = true
	isPiRunning := s.provider == "pi" && s.cmd != nil && s.stdin != nil
	s.mu.Unlock()
	if isPiRunning {
		go s.sendPiRPCCommand(map[string]any{"type": "new_session"})
	} else {
		s.restartPersistentProcess()
	}
	s.notify()
}

func (s *protocolSession) resumeSession(item protocolSessionItem) {
	history, histModel := loadSessionHistoryMessages(s.provider, item.path)
	s.mu.Lock()
	s.active = true
	s.messages = history
	if histModel != "" && s.model == "" {
		s.model = histModel
	}
	s.sessionID = item.id
	s.sessionPath = item.path
	s.opts.resumeLast = false
	s.lastError = ""
	s.statusNote = ""
	s.streamingIdx = -1
	s.toolGroupIdx = -1
	s.autoScroll = true
	isPiRunning := s.provider == "pi" && s.cmd != nil && s.stdin != nil
	s.mu.Unlock()

	if isPiRunning && item.path != "" {
		go s.sendPiRPCCommand(map[string]any{"type": "switch_session", "sessionPath": item.path})
	} else {
		s.restartPersistentProcess()
	}
	s.notify()
}

func (s *protocolSession) buildLaunchArgsLocked() []string {
	switch s.provider {
	case "pi":
		args := []string{"--mode", "rpc"}
		if s.sessionPath != "" {
			args = append(args, "--session", s.sessionPath)
		} else if s.opts.resumeLast {
			args = append(args, "--continue")
		}
		return args
	case "claude":
		args := []string{
			"--print",
			"--verbose",
			"--input-format", "stream-json",
			"--output-format", "stream-json",
			"--include-partial-messages",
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
		if s.sessionID != "" {
			args = append(args, "--resume", s.sessionID)
		} else if s.opts.resumeLast {
			args = append(args, "--continue")
		}
		return args
	case "codex":
		var args []string
		if s.sessionID != "" {
			args = []string{"exec", "resume", s.sessionID, "--json"}
		} else if s.opts.resumeLast {
			args = []string{"exec", "resume", "--last", "--json"}
		} else {
			args = []string{"exec", "--json"}
		}
		if s.opts.model != "" {
			args = append(args, "-m", s.opts.model)
		}
		if s.opts.thinking != "" {
			args = append(args, "-c", "model_reasoning_effort="+s.opts.thinking)
		}
		if s.opts.sandbox != "" && s.sessionID == "" && !s.opts.resumeLast {
			args = append(args, "-s", s.opts.sandbox)
		}
		args = append(args, "-")
		return args
	default:
		return nil
	}
}

func (s *protocolSession) sendPrompt(textVal string) {
	textVal = strings.TrimSpace(textVal)
	if textVal == "" {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.finalizeStreamingLocked()
	s.closeToolGroupLocked()
	s.messages = append(s.messages, chatMessage{
		role:      "user",
		sender:    "You",
		text:      textVal,
		timestamp: time.Now(),
	})
	if len(s.messages) > 200 {
		s.messages = s.messages[len(s.messages)-200:]
	}
	s.lastError = ""
	s.statusNote = ""
	s.running = true
	s.autoScroll = true
	provider := s.provider
	s.mu.Unlock()
	s.notify()

	switch provider {
	case "pi":
		go s.sendPiPrompt(textVal)
	case "claude":
		go s.sendClaudePrompt(textVal)
	case "codex":
		go s.sendCodexPrompt(textVal)
	default:
		s.setError(fmt.Sprintf("unsupported provider: %s", provider))
	}
}

func (s *protocolSession) setError(msg string) {
	s.mu.Lock()
	s.lastError = msg
	s.statusNote = ""
	s.running = false
	s.finalizeStreamingLocked()
	s.closeToolGroupLocked()
	s.autoScroll = true
	s.mu.Unlock()
	s.notify()
}

func (s *protocolSession) ensurePersistentProcessLocked() error {
	if s.cmd != nil && s.stdin != nil {
		return nil
	}
	bin, err := exec.LookPath(s.provider)
	if err != nil {
		return fmt.Errorf("%s CLI not found in PATH", s.provider)
	}
	args := s.buildLaunchArgsLocked()
	if len(args) == 0 {
		return fmt.Errorf("provider %s is not persistent", s.provider)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, args...)
	if s.cwd != "" {
		if info, err := os.Stat(s.cwd); err == nil && info.IsDir() {
			cmd.Dir = s.cwd
		}
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}
	s.cmd = cmd
	s.stdin = stdin
	s.cancel = cancel

	go s.readStderr(stderr)
	go s.readPersistentStdout(cmd, stdout)

	if s.provider == "pi" {
		_, _ = io.WriteString(stdin, `{"id":"init-state","type":"get_state"}`+"\n")
		_, _ = io.WriteString(stdin, `{"id":"init-models","type":"get_available_models"}`+"\n")
	}
	return nil
}

func (s *protocolSession) sendPiRPCCommand(cmdMap map[string]any) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if err := s.ensurePersistentProcessLocked(); err != nil {
		s.mu.Unlock()
		s.setError(err.Error())
		return
	}
	s.reqSeq++
	cmdMap["id"] = fmt.Sprintf("cmd-%d", s.reqSeq)
	payload, _ := json.Marshal(cmdMap)
	stdin := s.stdin
	s.mu.Unlock()

	if _, err := stdin.Write(append(payload, '\n')); err != nil {
		s.setError(err.Error())
	}
}

func (s *protocolSession) readStderr(r io.Reader) {
	br := bufio.NewReaderSize(r, 8*1024)
	for {
		line, err := br.ReadBytes('\n')
		if trimmed := strings.TrimSpace(string(line)); trimmed != "" {
			s.mu.Lock()
			s.stderrTail = trimmed
			s.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (s *protocolSession) readPersistentStdout(cmd *exec.Cmd, r io.Reader) {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		line, err := br.ReadBytes('\n')
		line = bytes.TrimSpace(line)
		if len(line) > 0 {
			s.mu.Lock()
			switch s.provider {
			case "pi":
				s.handlePiRPCLineLocked(line)
			case "claude":
				s.handleClaudeStreamLineLocked(line)
			}
			s.mu.Unlock()
			s.notify()
		}
		if err != nil {
			break
		}
	}
	waitErr := cmd.Wait()
	s.mu.Lock()
	if s.cmd == cmd {
		s.cmd = nil
		s.stdin = nil
		if s.cancel != nil {
			s.cancel()
			s.cancel = nil
		}
		if s.running && !s.closed {
			s.running = false
			s.finalizeStreamingLocked()
			s.closeToolGroupLocked()
			if s.lastError == "" {
				if s.stderrTail != "" {
					s.lastError = s.stderrTail
				} else if waitErr != nil {
					s.lastError = waitErr.Error()
				}
			}
		}
	}
	s.mu.Unlock()
	s.notify()
}

func (s *protocolSession) sendPiPrompt(textVal string) {
	s.sendPiRPCCommand(map[string]any{
		"type":    "prompt",
		"message": textVal,
	})
}

func (s *protocolSession) sendClaudePrompt(textVal string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if err := s.ensurePersistentProcessLocked(); err != nil {
		s.mu.Unlock()
		s.setError(err.Error())
		return
	}
	payload, _ := json.Marshal(map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": textVal,
		},
	})
	stdin := s.stdin
	s.mu.Unlock()

	if _, err := stdin.Write(append(payload, '\n')); err != nil {
		s.setError(err.Error())
	}
}

func (s *protocolSession) sendCodexPrompt(textVal string) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		s.setError("codex CLI not found in PATH")
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	args := s.buildLaunchArgsLocked()
	cwd := s.cwd
	ctx, cancel := context.WithCancel(context.Background())
	s.turnCancel = cancel
	s.mu.Unlock()

	cmd := exec.CommandContext(ctx, bin, args...)
	if cwd != "" {
		if info, err := os.Stat(cwd); err == nil && info.IsDir() {
			cmd.Dir = cwd
		}
	}
	cmd.Stdin = strings.NewReader(textVal)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		s.setError(err.Error())
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		s.setError(err.Error())
		return
	}
	if err := cmd.Start(); err != nil {
		cancel()
		s.setError(err.Error())
		return
	}
	go s.readStderr(stderr)

	br := bufio.NewReaderSize(stdout, 64*1024)
	for {
		line, err := br.ReadBytes('\n')
		line = bytes.TrimSpace(line)
		if len(line) > 0 {
			s.mu.Lock()
			s.handleCodexExecLineLocked(line)
			s.mu.Unlock()
			s.notify()
		}
		if err != nil {
			break
		}
	}
	waitErr := cmd.Wait()
	s.mu.Lock()
	s.turnCancel = nil
	s.finalizeStreamingLocked()
	s.closeToolGroupLocked()
	if s.running {
		s.running = false
		if waitErr != nil && ctx.Err() == nil && s.lastError == "" {
			if s.stderrTail != "" {
				s.lastError = s.stderrTail
			} else {
				s.lastError = waitErr.Error()
			}
		}
	}
	s.mu.Unlock()
	cancel()
	s.notify()
}

func (s *protocolSession) stopTurn() {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return
	}
	switch s.provider {
	case "pi":
		if s.stdin != nil {
			s.reqSeq++
			payload, _ := json.Marshal(map[string]any{
				"id":   fmt.Sprintf("abort-%d", s.reqSeq),
				"type": "abort",
			})
			stdin := s.stdin
			s.mu.Unlock()
			_, _ = stdin.Write(append(payload, '\n'))
			return
		}
	case "claude":
		if s.cmd != nil && s.cmd.Process != nil {
			_ = s.cmd.Process.Signal(os.Interrupt)
		}
	case "codex":
		if s.turnCancel != nil {
			s.turnCancel()
		}
	}
	s.running = false
	s.finalizeStreamingLocked()
	s.closeToolGroupLocked()
	s.mu.Unlock()
	s.notify()
}

func (s *protocolSession) close() {
	s.mu.Lock()
	s.closed = true
	s.running = false
	stdin := s.stdin
	cancel := s.cancel
	turnCancel := s.turnCancel
	cmd := s.cmd
	s.stdin = nil
	s.cancel = nil
	s.turnCancel = nil
	s.cmd = nil
	s.mu.Unlock()

	if turnCancel != nil {
		turnCancel()
	}
	if stdin != nil {
		_ = stdin.Close()
	}
	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Signal(os.Interrupt)
	}
}

// --- Protocol Line Parsers ---

func (s *protocolSession) handlePiRPCLineLocked(line []byte) {
	var rec struct {
		Type    string          `json:"type"`
		Command string          `json:"command"`
		Success bool            `json:"success"`
		Error   string          `json:"error"`
		Data    json.RawMessage `json:"data"`
		AssistantMessageEvent *struct {
			Type  string `json:"type"`
			Delta string `json:"delta"`
		} `json:"assistantMessageEvent"`
		ToolCallID string          `json:"toolCallId"`
		ToolName   string          `json:"toolName"`
		Args       json.RawMessage `json:"args"`
		Result     json.RawMessage `json:"result"`
		IsError    bool            `json:"isError"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	switch rec.Type {
	case "response":
		if !rec.Success && rec.Error != "" {
			s.lastError = rec.Error
			s.statusNote = ""
			if rec.Command == "prompt" {
				s.running = false
			}
			return
		}
		var data struct {
			SessionID     string `json:"sessionId"`
			ThinkingLevel string `json:"thinkingLevel"`
			Level         string `json:"level"`
			Disposition   string `json:"disposition"`
			Model         *struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"model"`
			Models []struct {
				Provider string `json:"provider"`
				ID       string `json:"id"`
				Name     string `json:"name"`
			} `json:"models"`
		}
		if len(rec.Data) > 0 && string(rec.Data) != "null" {
			_ = json.Unmarshal(rec.Data, &data)
		}
		if len(data.Models) > 0 {
			avail := make([]piModelOption, 0, len(data.Models))
			for _, m := range data.Models {
				if m.ID == "" {
					continue
				}
				name := m.Name
				if name == "" {
					name = m.ID
				}
				avail = append(avail, piModelOption{provider: m.Provider, id: m.ID, name: name})
			}
			s.availableModels = avail
		}
		if data.Model != nil {
			if data.Model.ID != "" {
				s.model = data.Model.ID
			} else if data.Model.Name != "" {
				s.model = data.Model.Name
			}
		}
		if data.ThinkingLevel != "" {
			s.thinking = data.ThinkingLevel
		} else if data.Level != "" {
			s.thinking = data.Level
		}
		if data.SessionID != "" {
			s.sessionID = data.SessionID
		}
		if rec.Command == "compact" {
			s.statusNote = "Compacted"
		}
		if rec.Command == "prompt" && data.Disposition == "handled" {
			s.running = false
		}
	case "message_update":
		if ev := rec.AssistantMessageEvent; ev != nil && ev.Type == "text_delta" {
			s.appendAssistantDeltaLocked(ev.Delta)
		}
	case "tool_execution_start":
		s.recordToolStartLocked(rec.ToolCallID, rec.ToolName, summarizeToolArgs(rec.Args))
	case "tool_execution_end":
		s.recordToolEndLocked(rec.ToolCallID, rec.ToolName, extractToolResultText(rec.Result), rec.IsError)
	case "agent_settled", "agent_end":
		s.finalizeStreamingLocked()
		s.closeToolGroupLocked()
		if rec.Type == "agent_settled" {
			s.running = false
		}
	}
}

func (s *protocolSession) handleClaudeStreamLineLocked(line []byte) {
	var rec struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		SessionID string `json:"session_id"`
		Model     string `json:"model"`
		IsError   bool   `json:"is_error"`
		Result    string `json:"result"`
		Event     *struct {
			Type  string `json:"type"`
			Delta *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
		} `json:"event"`
		Message *struct {
			Model   string `json:"model"`
			Content []struct {
				Type      string          `json:"type"`
				ID        string          `json:"id"`
				ToolUseID string          `json:"tool_use_id"`
				Text      string          `json:"text"`
				Name      string          `json:"name"`
				Input     json.RawMessage `json:"input"`
				Content   json.RawMessage `json:"content"`
				IsError   bool            `json:"is_error"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	if rec.SessionID != "" {
		s.sessionID = rec.SessionID
	}
	if rec.Model != "" {
		s.model = rec.Model
	}
	switch rec.Type {
	case "stream_event":
		if rec.Event != nil && rec.Event.Type == "content_block_delta" && rec.Event.Delta != nil && rec.Event.Delta.Type == "text_delta" {
			s.appendAssistantDeltaLocked(rec.Event.Delta.Text)
		}
	case "user":
		// Claude emits tool_result blocks inside user records.
		if rec.Message != nil {
			for _, b := range rec.Message.Content {
				if b.Type == "tool_result" {
					s.recordToolEndLocked(b.ToolUseID, "", extractToolResultText(b.Content), b.IsError)
				}
			}
		}
	case "assistant":
		if rec.Message != nil {
			if rec.Message.Model != "" {
				s.model = rec.Message.Model
			}
			var textParts []string
			for _, b := range rec.Message.Content {
				switch b.Type {
				case "text":
					if strings.TrimSpace(b.Text) != "" {
						textParts = append(textParts, b.Text)
					}
				case "tool_use":
					s.recordToolStartLocked(b.ID, b.Name, summarizeToolArgs(b.Input))
				}
			}
			if len(textParts) > 0 {
				s.setAssistantFinalLocked(strings.Join(textParts, "\n"))
			}
		}
	case "result":
		s.finalizeStreamingLocked()
		s.closeToolGroupLocked()
		s.running = false
		if rec.IsError && rec.Result != "" {
			s.lastError = rec.Result
		}
	}
}

func (s *protocolSession) handleCodexExecLineLocked(line []byte) {
	var rec struct {
		Type     string `json:"type"`
		ThreadID string `json:"thread_id"`
		Message  string `json:"message"`
		Error    *struct {
			Message string `json:"message"`
		} `json:"error"`
		Item *struct {
			ID               string          `json:"id"`
			Type             string          `json:"type"`
			Text             string          `json:"text"`
			Tool             string          `json:"tool"`
			Name             string          `json:"name"`
			Command          string          `json:"command"`
			AggregatedOutput string          `json:"aggregated_output"`
			ExitCode         *int            `json:"exit_code"`
			Arguments        json.RawMessage `json:"arguments"`
			Result           json.RawMessage `json:"result"`
		} `json:"item"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	switch rec.Type {
	case "thread.started":
		if rec.ThreadID != "" {
			s.sessionID = rec.ThreadID
		}
	case "item.started":
		if rec.Item != nil {
			switch rec.Item.Type {
			case "command_execution":
				s.recordToolStartLocked(rec.Item.ID, "command_execution", rec.Item.Command)
			case "file_change":
				s.recordToolStartLocked(rec.Item.ID, "file_change", "")
			case "mcp_tool_call":
				name := rec.Item.Tool
				if name == "" {
					name = rec.Item.Name
				}
				if name == "" {
					name = "mcp_tool"
				}
				s.recordToolStartLocked(rec.Item.ID, name, summarizeToolArgs(rec.Item.Arguments))
			}
		}
	case "item.completed":
		if rec.Item != nil {
			switch rec.Item.Type {
			case "agent_message":
				if strings.TrimSpace(rec.Item.Text) != "" {
					s.setAssistantFinalLocked(rec.Item.Text)
				}
			case "command_execution":
				isErr := rec.Item.ExitCode != nil && *rec.Item.ExitCode != 0
				s.recordToolEndLocked(rec.Item.ID, "command_execution", rec.Item.AggregatedOutput, isErr)
			case "file_change":
				s.recordToolEndLocked(rec.Item.ID, "file_change", "", false)
			case "mcp_tool_call":
				s.recordToolEndLocked(rec.Item.ID, rec.Item.Tool, extractToolResultText(rec.Item.Result), false)
			}
		}
	case "turn.completed":
		s.finalizeStreamingLocked()
		s.closeToolGroupLocked()
		s.running = false
	case "turn.failed":
		s.finalizeStreamingLocked()
		s.closeToolGroupLocked()
		s.running = false
		if rec.Error != nil && rec.Error.Message != "" {
			s.lastError = rec.Error.Message
		}
	case "error":
		if rec.Message != "" {
			s.lastError = rec.Message
		}
	}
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
