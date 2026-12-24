package goagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ClaudeDriver speaks Claude Code's native bidirectional stream-json CLI protocol:
//
//	claude -p --input-format stream-json --output-format stream-json --verbose
type ClaudeDriver struct{}

func (ClaudeDriver) Kind() AgentKind { return AgentClaude }

func (ClaudeDriver) Start(_ context.Context, opts SessionOptions) (Session, error) {
	binary := strings.TrimSpace(opts.Binary)
	if binary == "" {
		binary = "claude"
	}
	args := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
	}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}
	if opts.PermissionMode != "" {
		args = append(args, "--permission-mode", opts.PermissionMode)
	}
	if opts.ApprovalPolicy != "" {
		args = append(args, "--permission-prompt-tool", "stdio")
	}
	if opts.MCPConfig != "" {
		args = append(args, "--mcp-config", opts.MCPConfig)
	}
	if opts.NoSession {
		args = append(args, "--no-session-persistence")
	}
	args = append(args, opts.ExtraArgs...)

	proc, err := startJSONLProcess(binary, args, opts.CWD, opts.Env)
	if err != nil {
		return nil, err
	}
	policy := opts.ApprovalPolicy
	if policy == "" {
		policy = ApprovalDeny
	}
	s := &claudeSession{
		proc:           proc,
		approvalPolicy: policy,
		onEvent:        opts.OnEvent,
		incoming:       make(chan []byte, 256),
		readDone:       make(chan struct{}),
	}
	go s.readLoop()
	return s, nil
}

type claudeSession struct {
	proc           *jsonlProcess
	approvalPolicy ApprovalPolicy
	onEvent        func(Event)

	turnMu     sync.Mutex
	metaMu     sync.RWMutex
	emitMu     sync.Mutex
	sessionID  string
	turnCount  int
	eventSeq   atomic.Uint64
	reqCounter atomic.Uint64

	incoming chan []byte
	readErr  error
	readDone chan struct{}
}

func (s *claudeSession) Kind() AgentKind { return AgentClaude }

func (s *claudeSession) SessionID() string {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.sessionID
}

func (s *claudeSession) emit(evType, text string, detail map[string]any) {
	if s.onEvent == nil {
		return
	}
	s.emitMu.Lock()
	defer s.emitMu.Unlock()
	s.onEvent(Event{
		Seq:       s.eventSeq.Add(1),
		Timestamp: time.Now().UTC(),
		Type:      evType,
		Text:      text,
		Detail:    detail,
	})
}

func (s *claudeSession) readLoop() {
	defer close(s.readDone)
	defer close(s.incoming)
	for {
		line, err := s.proc.readRecord()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				s.readErr = err
			}
			return
		}
		// Handle server-initiated control/permission requests immediately so
		// the CLI never stalls waiting for a control_response.
		if s.maybeHandleControlRequest(line) {
			continue
		}
		cp := append([]byte(nil), line...)
		s.incoming <- cp
	}
}

func (s *claudeSession) maybeHandleControlRequest(line []byte) bool {
	var env struct {
		Type    string `json:"type"`
		Request *struct {
			Subtype   string         `json:"subtype"`
			RequestID string         `json:"request_id"`
			ToolName  string         `json:"tool_name"`
			ToolInput map[string]any `json:"tool_input"`
		} `json:"request"`
	}
	if err := json.Unmarshal(line, &env); err != nil {
		return false
	}
	if env.Type != "sdk_control_request" && env.Type != "control_request" {
		return false
	}
	if env.Request == nil {
		return false
	}
	if env.Request.Subtype == "permission" || env.Request.Subtype == "can_use_tool" {
		behavior := "deny"
		respPayload := map[string]any{"behavior": behavior, "message": "denied by water headless approval policy"}
		if s.approvalPolicy == ApprovalAutoApprove {
			behavior = "allow"
			respPayload = map[string]any{"behavior": behavior}
		}
		s.emit("approval", fmt.Sprintf("permission %s for %s", behavior, env.Request.ToolName), map[string]any{
			"request_id": env.Request.RequestID,
			"tool_name":  env.Request.ToolName,
			"behavior":   behavior,
		})
		_ = s.proc.writeRecord(map[string]any{
			"type": "control_response",
			"response": map[string]any{
				"subtype":    "success",
				"request_id": env.Request.RequestID,
				"response":   respPayload,
			},
		})
		return true
	}
	return false
}

func (s *claudeSession) SendTurn(ctx context.Context, prompt string) (TurnResult, error) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()

	started := time.Now().UTC()
	s.turnCount++
	res := TurnResult{
		TurnIndex: s.turnCount,
		Prompt:    prompt,
		StartedAt: started,
	}

	userMsg := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": prompt,
		},
	}
	if sid := s.SessionID(); sid != "" {
		userMsg["session_id"] = sid
	}
	if err := s.proc.writeRecord(userMsg); err != nil {
		res.EndedAt = time.Now().UTC()
		res.IsError = true
		res.Error = err.Error()
		return res, fmt.Errorf("claude write prompt: %w", err)
	}

	var streamed strings.Builder
	var lastAssistantText string

	for {
		select {
		case <-ctx.Done():
			_ = s.Interrupt(context.Background())
			res.EndedAt = time.Now().UTC()
			res.Text = firstNonEmpty(lastAssistantText, streamed.String())
			res.IsError = true
			res.Error = ctx.Err().Error()
			return res, ctx.Err()
		case line, ok := <-s.incoming:
			if !ok {
				res.EndedAt = time.Now().UTC()
				res.Text = firstNonEmpty(lastAssistantText, streamed.String())
				errMsg := "claude stream closed before result"
				if s.readErr != nil {
					errMsg = s.readErr.Error()
				} else if stderr := strings.TrimSpace(s.proc.stderrText()); stderr != "" {
					errMsg = errMsg + ": " + stderr
				}
				res.IsError = true
				res.Error = errMsg
				return res, errors.New(errMsg)
			}

			var rec map[string]any
			if err := json.Unmarshal(line, &rec); err != nil {
				continue
			}
			typ, _ := rec["type"].(string)
			if sid, _ := rec["session_id"].(string); sid != "" {
				s.metaMu.Lock()
				s.sessionID = sid
				s.metaMu.Unlock()
				res.SessionID = sid
			}

			switch typ {
			case "system":
				subtype, _ := rec["subtype"].(string)
				s.emit("init", subtype, rec)

			case "stream_event", "stream":
				delta := extractClaudeDelta(rec)
				if delta != "" {
					streamed.WriteString(delta)
					s.emit("text_delta", delta, nil)
				}

			case "assistant":
				text, tools := extractClaudeAssistantContent(rec)
				if text != "" {
					lastAssistantText = text
					s.emit("assistant", text, nil)
				}
				for _, t := range tools {
					s.emit("tool_use", t, nil)
				}

			case "result":
				resultText, _ := rec["result"].(string)
				isErr, _ := rec["is_error"].(bool)
				cost, _ := rec["total_cost_usd"].(float64)
				res.EndedAt = time.Now().UTC()
				res.Text = firstNonEmpty(resultText, lastAssistantText, streamed.String())
				res.CostUSD = cost
				res.IsError = isErr
				res.Metadata = map[string]any{}
				if sub, _ := rec["subtype"].(string); sub != "" {
					res.Metadata["subtype"] = sub
				}
				if usage, ok := rec["usage"]; ok {
					res.Metadata["usage"] = usage
				}
				if isErr {
					errText := firstNonEmpty(resultText, "claude reported error result")
					res.Error = errText
					s.emit("error", errText, res.Metadata)
					return res, errors.New(errText)
				}
				s.emit("turn_completed", res.Text, res.Metadata)
				return res, nil
			}
		}
	}
}

func (s *claudeSession) Interrupt(_ context.Context) error {
	reqID := fmt.Sprintf("water-int-%d", s.reqCounter.Add(1))
	err := s.proc.writeRecord(map[string]any{
		"type":       "control_request",
		"request_id": reqID,
		"request": map[string]any{
			"subtype":    "interrupt",
			"request_id": reqID,
		},
	})
	if err != nil {
		return s.proc.signalInterrupt()
	}
	return nil
}

func (s *claudeSession) Close() error {
	return s.proc.closeGracefully()
}

func extractClaudeDelta(rec map[string]any) string {
	ev, _ := rec["event"].(map[string]any)
	if ev == nil {
		return ""
	}
	if delta, _ := ev["delta"].(map[string]any); delta != nil {
		if text, _ := delta["text"].(string); text != "" {
			return text
		}
	}
	if text, _ := ev["text"].(string); text != "" {
		return text
	}
	return ""
}

func extractClaudeAssistantContent(rec map[string]any) (string, []string) {
	msg, _ := rec["message"].(map[string]any)
	if msg == nil {
		return "", nil
	}
	content, _ := msg["content"].([]any)
	var textParts []string
	var tools []string
	for _, item := range content {
		block, _ := item.(map[string]any)
		if block == nil {
			continue
		}
		switch block["type"] {
		case "text":
			if t, _ := block["text"].(string); t != "" {
				textParts = append(textParts, t)
			}
		case "tool_use":
			if name, _ := block["name"].(string); name != "" {
				tools = append(tools, name)
			}
		}
	}
	return strings.Join(textParts, ""), tools
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
