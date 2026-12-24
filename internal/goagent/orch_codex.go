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

// CodexDriver speaks OpenAI Codex's native bidirectional JSON-RPC 2.0
// `codex app-server` protocol over stdio JSONL.
type CodexDriver struct{}

func (CodexDriver) Kind() AgentKind { return AgentCodex }

func (CodexDriver) Start(ctx context.Context, opts SessionOptions) (Session, error) {
	binary := strings.TrimSpace(opts.Binary)
	if binary == "" {
		binary = "codex"
	}
	args := append([]string{"app-server"}, opts.ExtraArgs...)
	proc, err := startJSONLProcess(binary, args, opts.CWD, opts.Env)
	if err != nil {
		return nil, err
	}
	policy := opts.ApprovalPolicy
	if policy == "" {
		policy = ApprovalDeny
	}
	s := &codexSession{
		proc:           proc,
		opts:           opts,
		approvalPolicy: policy,
		onEvent:        opts.OnEvent,
		pending:        make(map[int64]chan codexRPCResponse),
		notifs:         make(chan codexRPCMessage, 256),
		readDone:       make(chan struct{}),
	}
	go s.readLoop()

	if err := s.handshake(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

type codexRPCMessage struct {
	ID     *int64          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type codexRPCResponse struct {
	result json.RawMessage
	err    error
}

type codexSession struct {
	proc           *jsonlProcess
	opts           SessionOptions
	approvalPolicy ApprovalPolicy
	onEvent        func(Event)

	turnMu      sync.Mutex
	metaMu      sync.RWMutex
	emitMu      sync.Mutex
	threadID    string
	activeTurn  string
	turnCount   int
	eventSeq    atomic.Uint64
	nextReqID   atomic.Int64
	pendingMu   sync.Mutex
	pending     map[int64]chan codexRPCResponse
	notifs      chan codexRPCMessage
	readErr     error
	readDone    chan struct{}
}

func (s *codexSession) Kind() AgentKind { return AgentCodex }

func (s *codexSession) SessionID() string {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.threadID
}

func (s *codexSession) emit(evType, text string, detail map[string]any) {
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

func (s *codexSession) readLoop() {
	defer func() {
		s.pendingMu.Lock()
		err := s.readErr
		if err == nil {
			err = errors.New("codex app-server closed")
			if stderr := strings.TrimSpace(s.proc.stderrText()); stderr != "" {
				err = fmt.Errorf("%s: %s", err.Error(), stderr)
			}
		}
		for id, ch := range s.pending {
			ch <- codexRPCResponse{err: err}
			delete(s.pending, id)
		}
		s.pendingMu.Unlock()
		close(s.notifs)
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
		var msg codexRPCMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}

		// Response to one of our client-initiated requests.
		if msg.ID != nil && msg.Method == "" {
			s.pendingMu.Lock()
			ch, ok := s.pending[*msg.ID]
			if ok {
				delete(s.pending, *msg.ID)
			}
			s.pendingMu.Unlock()
			if ok {
				if msg.Error != nil {
					ch <- codexRPCResponse{err: fmt.Errorf("codex rpc error %d: %s", msg.Error.Code, msg.Error.Message)}
				} else {
					ch <- codexRPCResponse{result: msg.Result}
				}
			}
			continue
		}

		// Server-initiated request (such as command/patch approval).
		if msg.ID != nil && msg.Method != "" {
			s.handleServerRequest(msg)
			continue
		}

		// Server notification.
		if msg.Method != "" {
			select {
			case s.notifs <- msg:
			default:
				// Drop oldest only if consumer is stalled; bounded queue prevents deadlock.
				select {
				case <-s.notifs:
				default:
				}
				s.notifs <- msg
			}
		}
	}
}

func (s *codexSession) handleServerRequest(msg codexRPCMessage) {
	decision := "decline"
	if s.approvalPolicy == ApprovalAutoApprove {
		decision = "accept"
	}
	s.emit("approval", fmt.Sprintf("%s -> %s", msg.Method, decision), map[string]any{
		"method":   msg.Method,
		"decision": decision,
	})
	_ = s.proc.writeRecord(map[string]any{
		"id": *msg.ID,
		"result": map[string]any{
			"decision": decision,
		},
	})
}

func (s *codexSession) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := s.nextReqID.Add(1)
	ch := make(chan codexRPCResponse, 1)
	s.pendingMu.Lock()
	s.pending[id] = ch
	s.pendingMu.Unlock()

	req := map[string]any{
		"id":     id,
		"method": method,
		"params": params,
	}
	if err := s.proc.writeRecord(req); err != nil {
		s.pendingMu.Lock()
		delete(s.pending, id)
		s.pendingMu.Unlock()
		return nil, err
	}

	select {
	case <-ctx.Done():
		s.pendingMu.Lock()
		delete(s.pending, id)
		s.pendingMu.Unlock()
		return nil, ctx.Err()
	case resp := <-ch:
		return resp.result, resp.err
	}
}

func (s *codexSession) notify(method string, params any) error {
	req := map[string]any{"method": method}
	if params != nil {
		req["params"] = params
	}
	return s.proc.writeRecord(req)
}

func (s *codexSession) handshake(ctx context.Context) error {
	initParams := map[string]any{
		"clientInfo": map[string]any{
			"name":    "water",
			"version": "1.0.0",
		},
		"capabilities": map[string]any{},
	}
	if _, err := s.call(ctx, "initialize", initParams); err != nil {
		return fmt.Errorf("codex initialize: %w", err)
	}
	_ = s.notify("initialized", map[string]any{})

	threadParams := map[string]any{}
	if s.opts.CWD != "" {
		threadParams["cwd"] = s.opts.CWD
	}
	if s.opts.Model != "" {
		threadParams["model"] = s.opts.Model
	}
	if s.opts.Sandbox != "" {
		threadParams["sandbox"] = s.opts.Sandbox
	}
	raw, err := s.call(ctx, "thread/start", threadParams)
	if err != nil {
		return fmt.Errorf("codex thread/start: %w", err)
	}
	threadID := extractCodexThreadID(raw)
	if threadID == "" {
		return fmt.Errorf("codex thread/start returned no threadId: %s", string(raw))
	}
	s.metaMu.Lock()
	s.threadID = threadID
	s.metaMu.Unlock()
	s.emit("init", "thread started", map[string]any{"thread_id": threadID})
	return nil
}

func (s *codexSession) SendTurn(ctx context.Context, prompt string) (TurnResult, error) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()

	started := time.Now().UTC()
	s.turnCount++
	threadID := s.SessionID()
	res := TurnResult{
		TurnIndex: s.turnCount,
		Prompt:    prompt,
		SessionID: threadID,
		StartedAt: started,
	}

	// Drain stale notifications from any previous idle period.
	for {
		select {
		case <-s.notifs:
		default:
			goto startTurn
		}
	}

startTurn:
	params := map[string]any{
		"threadId": threadID,
		"input": []map[string]any{
			{"type": "text", "text": prompt},
		},
	}
	if s.opts.Model != "" {
		params["model"] = s.opts.Model
	}
	if s.opts.Sandbox != "" {
		params["sandbox"] = s.opts.Sandbox
	}

	raw, err := s.call(ctx, "turn/start", params)
	if err != nil {
		res.EndedAt = time.Now().UTC()
		res.IsError = true
		res.Error = err.Error()
		return res, fmt.Errorf("codex turn/start: %w", err)
	}
	turnID := extractCodexTurnID(raw)
	s.metaMu.Lock()
	s.activeTurn = turnID
	s.metaMu.Unlock()
	defer func() {
		s.metaMu.Lock()
		s.activeTurn = ""
		s.metaMu.Unlock()
	}()
	res.TurnID = turnID

	// Some implementations return finalMessage synchronously on turn/start; handle it cleanly.
	var syncReply struct {
		FinalMessage string `json:"finalMessage"`
	}
	if json.Unmarshal(raw, &syncReply) == nil && strings.TrimSpace(syncReply.FinalMessage) != "" {
		res.EndedAt = time.Now().UTC()
		res.Text = syncReply.FinalMessage
		s.emit("turn_completed", res.Text, map[string]any{"turn_id": turnID})
		return res, nil
	}

	var streamed strings.Builder
	var completedMessage string

	for {
		select {
		case <-ctx.Done():
			_ = s.Interrupt(context.Background())
			res.EndedAt = time.Now().UTC()
			res.Text = firstNonEmpty(completedMessage, streamed.String())
			res.IsError = true
			res.Error = ctx.Err().Error()
			return res, ctx.Err()
		case notif, ok := <-s.notifs:
			if !ok {
				res.EndedAt = time.Now().UTC()
				res.Text = firstNonEmpty(completedMessage, streamed.String())
				errMsg := "codex app-server closed before turn/completed"
				if stderr := strings.TrimSpace(s.proc.stderrText()); stderr != "" {
					errMsg = errMsg + ": " + stderr
				}
				res.IsError = true
				res.Error = errMsg
				return res, errors.New(errMsg)
			}

			var payload map[string]any
			_ = json.Unmarshal(notif.Params, &payload)

			switch notif.Method {
			case "item/agentMessage/delta", "agentMessage/delta":
				if delta, _ := payload["delta"].(string); delta != "" {
					streamed.WriteString(delta)
					s.emit("text_delta", delta, nil)
				}
			case "item/completed":
				if item, _ := payload["item"].(map[string]any); item != nil {
					if typ, _ := item["type"].(string); typ == "agentMessage" || typ == "message" {
						if txt := extractCodexItemText(item); txt != "" {
							completedMessage = txt
							s.emit("assistant", txt, nil)
						}
					} else if typ != "" {
						s.emit("tool_use", typ, item)
					}
				}
			case "turn/completed":
				res.EndedAt = time.Now().UTC()
				if msg, _ := payload["finalMessage"].(string); msg != "" {
					completedMessage = msg
				}
				res.Text = firstNonEmpty(completedMessage, streamed.String())
				status := extractCodexTurnStatus(payload)
				if status == "failed" || status == "error" {
					errText := firstNonEmpty(extractCodexError(payload), "codex turn failed")
					res.IsError = true
					res.Error = errText
					s.emit("error", errText, payload)
					return res, errors.New(errText)
				}
				s.emit("turn_completed", res.Text, payload)
				return res, nil
			case "error":
				errText := firstNonEmpty(extractCodexError(payload), "codex app-server error")
				s.emit("error", errText, payload)
			}
		}
	}
}

func (s *codexSession) Interrupt(ctx context.Context) error {
	s.metaMu.RLock()
	threadID := s.threadID
	turnID := s.activeTurn
	s.metaMu.RUnlock()
	if threadID == "" {
		return s.proc.signalInterrupt()
	}
	params := map[string]any{"threadId": threadID}
	if turnID != "" {
		params["turnId"] = turnID
	}
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err := s.call(callCtx, "turn/interrupt", params)
	return err
}

func (s *codexSession) Close() error {
	return s.proc.closeGracefully()
}

func extractCodexThreadID(raw json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	if id, _ := m["threadId"].(string); id != "" {
		return id
	}
	if th, _ := m["thread"].(map[string]any); th != nil {
		if id, _ := th["id"].(string); id != "" {
			return id
		}
	}
	return ""
}

func extractCodexTurnID(raw json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	if id, _ := m["turnId"].(string); id != "" {
		return id
	}
	if t, _ := m["turn"].(map[string]any); t != nil {
		if id, _ := t["id"].(string); id != "" {
			return id
		}
	}
	return ""
}

func extractCodexItemText(item map[string]any) string {
	if txt, _ := item["text"].(string); txt != "" {
		return txt
	}
	if content, _ := item["content"].([]any); len(content) > 0 {
		var b strings.Builder
		for _, c := range content {
			if part, _ := c.(map[string]any); part != nil {
				if t, _ := part["text"].(string); t != "" {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	}
	return ""
}

func extractCodexTurnStatus(payload map[string]any) string {
	if s, _ := payload["status"].(string); s != "" {
		return s
	}
	if t, _ := payload["turn"].(map[string]any); t != nil {
		if s, _ := t["status"].(string); s != "" {
			return s
		}
	}
	return ""
}

func extractCodexError(payload map[string]any) string {
	if msg, _ := payload["message"].(string); msg != "" {
		return msg
	}
	if errObj, _ := payload["error"].(map[string]any); errObj != nil {
		if msg, _ := errObj["message"].(string); msg != "" {
			return msg
		}
	}
	if t, _ := payload["turn"].(map[string]any); t != nil {
		if errObj, _ := t["error"].(map[string]any); errObj != nil {
			if msg, _ := errObj["message"].(string); msg != "" {
				return msg
			}
		}
	}
	return ""
}
