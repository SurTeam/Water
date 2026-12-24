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

// PiDriver speaks Pi Coding Agent's native `--mode rpc` bidirectional JSONL protocol.
type PiDriver struct{}

func (PiDriver) Kind() AgentKind { return AgentPi }

func (PiDriver) Start(_ context.Context, opts SessionOptions) (Session, error) {
	binary := strings.TrimSpace(opts.Binary)
	if binary == "" {
		binary = "pi"
	}
	args := []string{"--mode", "rpc"}
	if opts.NoSession {
		args = append(args, "--no-session")
	}
	if opts.Provider != "" {
		args = append(args, "--provider", opts.Provider)
	}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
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
	s := &piSession{
		proc:           proc,
		approvalPolicy: policy,
		onEvent:        opts.OnEvent,
		pending:        make(map[string]chan piCommandResponse),
		events:         make(chan map[string]any, 256),
		readDone:       make(chan struct{}),
	}
	go s.readLoop()
	return s, nil
}

type piCommandResponse struct {
	command string
	success bool
	data    map[string]any
	errMsg  string
}

type piSession struct {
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

	pendingMu sync.Mutex
	pending   map[string]chan piCommandResponse
	events    chan map[string]any
	readErr   error
	readDone  chan struct{}
}

func (s *piSession) Kind() AgentKind { return AgentPi }

func (s *piSession) SessionID() string {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.sessionID
}

func (s *piSession) emit(evType, text string, detail map[string]any) {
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

func (s *piSession) readLoop() {
	defer func() {
		s.pendingMu.Lock()
		errMsg := "pi rpc process closed"
		if s.readErr != nil {
			errMsg = s.readErr.Error()
		} else if stderr := strings.TrimSpace(s.proc.stderrText()); stderr != "" {
			errMsg = errMsg + ": " + stderr
		}
		for id, ch := range s.pending {
			ch <- piCommandResponse{success: false, errMsg: errMsg}
			delete(s.pending, id)
		}
		s.pendingMu.Unlock()
		close(s.events)
		close(s.readDone)
	}()

	for {
		line, err := s.proc.readRecord()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				s.readErr = err
			}
			return
		}
		var rec map[string]any
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		typ, _ := rec["type"].(string)

		if typ == "response" {
			id, _ := rec["id"].(string)
			cmd, _ := rec["command"].(string)
			success, _ := rec["success"].(bool)
			data, _ := rec["data"].(map[string]any)
			errMsg, _ := rec["error"].(string)
			if id != "" {
				s.pendingMu.Lock()
				ch, ok := s.pending[id]
				if ok {
					delete(s.pending, id)
				}
				s.pendingMu.Unlock()
				if ok {
					ch <- piCommandResponse{command: cmd, success: success, data: data, errMsg: errMsg}
				}
			}
			continue
		}

		if typ == "extension_ui_request" {
			s.handleExtensionUIRequest(rec)
			continue
		}

		select {
		case s.events <- rec:
		default:
			select {
			case <-s.events:
			default:
			}
			s.events <- rec
		}
	}
}

func (s *piSession) handleExtensionUIRequest(rec map[string]any) {
	id, _ := rec["id"].(string)
	if id == "" {
		return
	}
	method, _ := rec["method"].(string)
	resp := map[string]any{
		"type":      "extension_ui_response",
		"id":        id,
		"cancelled": true,
	}
	if method == "confirm" {
		resp["cancelled"] = false
		resp["confirmed"] = s.approvalPolicy == ApprovalAutoApprove
	}
	s.emit("approval", fmt.Sprintf("extension_ui_request %s", method), rec)
	_ = s.proc.writeRecord(resp)
}

func (s *piSession) sendCommand(ctx context.Context, cmdType string, fields map[string]any) (piCommandResponse, error) {
	id := fmt.Sprintf("water-pi-%d", s.reqCounter.Add(1))
	ch := make(chan piCommandResponse, 1)
	s.pendingMu.Lock()
	s.pending[id] = ch
	s.pendingMu.Unlock()

	payload := map[string]any{
		"id":   id,
		"type": cmdType,
	}
	for k, v := range fields {
		payload[k] = v
	}
	if err := s.proc.writeRecord(payload); err != nil {
		s.pendingMu.Lock()
		delete(s.pending, id)
		s.pendingMu.Unlock()
		return piCommandResponse{}, err
	}

	select {
	case <-ctx.Done():
		s.pendingMu.Lock()
		delete(s.pending, id)
		s.pendingMu.Unlock()
		return piCommandResponse{}, ctx.Err()
	case resp := <-ch:
		if !resp.success {
			msg := firstNonEmpty(resp.errMsg, fmt.Sprintf("pi command %s failed", cmdType))
			return resp, errors.New(msg)
		}
		return resp, nil
	}
}

func (s *piSession) SendTurn(ctx context.Context, prompt string) (TurnResult, error) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()

	started := time.Now().UTC()
	s.turnCount++
	res := TurnResult{
		TurnIndex: s.turnCount,
		Prompt:    prompt,
		StartedAt: started,
	}

	// Drain any prior idle events before starting a new turn.
	for {
		select {
		case <-s.events:
		default:
			goto sendPrompt
		}
	}

sendPrompt:
	resp, err := s.sendCommand(ctx, "prompt", map[string]any{
		"message": prompt,
	})
	if err != nil {
		res.EndedAt = time.Now().UTC()
		res.IsError = true
		res.Error = err.Error()
		return res, err
	}

	// Per Pi RPC spec: disposition == "handled" means no agent run started,
	// so do not wait for agent_settled.
	if resp.data != nil {
		if disp, _ := resp.data["disposition"].(string); disp == "handled" {
			res.EndedAt = time.Now().UTC()
			res.Metadata = resp.data
			s.emit("turn_completed", "", resp.data)
			return res, nil
		}
	}

	var streamed strings.Builder
	var finalAssistant string

	for {
		select {
		case <-ctx.Done():
			_ = s.Interrupt(context.Background())
			res.EndedAt = time.Now().UTC()
			res.Text = firstNonEmpty(finalAssistant, streamed.String())
			res.IsError = true
			res.Error = ctx.Err().Error()
			return res, ctx.Err()
		case rec, ok := <-s.events:
			if !ok {
				res.EndedAt = time.Now().UTC()
				res.Text = firstNonEmpty(finalAssistant, streamed.String())
				errMsg := "pi rpc closed before agent_settled"
				if stderr := strings.TrimSpace(s.proc.stderrText()); stderr != "" {
					errMsg = errMsg + ": " + stderr
				}
				res.IsError = true
				res.Error = errMsg
				return res, errors.New(errMsg)
			}

			if sid, _ := rec["sessionId"].(string); sid != "" {
				s.metaMu.Lock()
				s.sessionID = sid
				s.metaMu.Unlock()
				res.SessionID = sid
			}

			typ, _ := rec["type"].(string)
			switch typ {
			case "message_update":
				if ev, _ := rec["assistantMessageEvent"].(map[string]any); ev != nil {
					if ev["type"] == "text_delta" {
						if delta, _ := ev["delta"].(string); delta != "" {
							streamed.WriteString(delta)
							s.emit("text_delta", delta, nil)
						}
					}
				}
			case "tool_execution_start":
				toolName, _ := rec["toolName"].(string)
				s.emit("tool_use", toolName, rec)
			case "agent_end":
				if txt := extractPiAssistantFromMessages(rec["messages"]); txt != "" {
					finalAssistant = txt
					s.emit("assistant", txt, nil)
				}
			case "agent_settled":
				res.EndedAt = time.Now().UTC()
				res.Text = firstNonEmpty(finalAssistant, streamed.String())
				s.emit("turn_completed", res.Text, rec)
				return res, nil
			}
		}
	}
}

func (s *piSession) Interrupt(ctx context.Context) error {
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err := s.sendCommand(callCtx, "abort", nil)
	return err
}

func (s *piSession) Close() error {
	return s.proc.closeGracefully()
}

func extractPiAssistantFromMessages(raw any) string {
	msgs, _ := raw.([]any)
	var last string
	for _, m := range msgs {
		mm, _ := m.(map[string]any)
		if mm == nil || mm["role"] != "assistant" {
			continue
		}
		if text, _ := mm["content"].(string); text != "" {
			last = text
			continue
		}
		if blocks, _ := mm["content"].([]any); len(blocks) > 0 {
			var parts []string
			for _, b := range blocks {
				if bm, _ := b.(map[string]any); bm != nil && bm["type"] == "text" {
					if t, _ := bm["text"].(string); t != "" {
						parts = append(parts, t)
					}
				}
			}
			if joined := strings.Join(parts, ""); joined != "" {
				last = joined
			}
		}
	}
	return last
}
