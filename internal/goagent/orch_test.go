package goagent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestHelperDaemonProcess is invoked as a subprocess by driver tests to
// simulate native claude (stream-json), codex (app-server), and pi (--mode rpc)
// daemons with zero external dependencies.
func TestHelperDaemonProcess(t *testing.T) {
	mode := os.Getenv("WATER_MOCK_DAEMON")
	if mode == "" {
		return
	}
	defer os.Exit(0)

	reader := bufio.NewReader(os.Stdin)
	writeJSON := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = os.Stdout.Write(append(b, '\n'))
	}

	switch mode {
	case "claude":
		writeJSON(map[string]any{"type": "system", "subtype": "init", "session_id": "claude-sess-1"})
		turn := 0
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return
			}
			var msg map[string]any
			if json.Unmarshal(line, &msg) != nil {
				continue
			}
			if msg["type"] == "control_request" {
				req, _ := msg["request"].(map[string]any)
				if req != nil && req["subtype"] == "interrupt" {
					writeJSON(map[string]any{
						"type": "control_response",
						"response": map[string]any{
							"subtype":    "success",
							"request_id": req["request_id"],
						},
					})
				}
				continue
			}
			if msg["type"] != "user" {
				continue
			}
			turn++
			// Simulate a permission control request on turn 1.
			if turn == 1 {
				writeJSON(map[string]any{
					"type": "sdk_control_request",
					"request": map[string]any{
						"subtype":    "permission",
						"request_id": "perm-1",
						"tool_name":  "Bash",
						"tool_input": map[string]any{"command": "echo hi"},
					},
				})
				respLine, err := reader.ReadBytes('\n')
				if err != nil {
					return
				}
				var ctrlResp map[string]any
				_ = json.Unmarshal(respLine, &ctrlResp)
				behavior := ""
				if r, _ := ctrlResp["response"].(map[string]any); r != nil {
					if inner, _ := r["response"].(map[string]any); inner != nil {
						behavior, _ = inner["behavior"].(string)
					}
				}
				writeJSON(map[string]any{
					"type": "stream_event",
					"event": map[string]any{
						"delta": map[string]any{"text": "perm=" + behavior + " "},
					},
				})
			}
			userPayload, _ := msg["message"].(map[string]any)
			prompt, _ := userPayload["content"].(string)
			reply := fmt.Sprintf("claude-turn-%d:%s", turn, prompt)
			writeJSON(map[string]any{
				"type": "assistant",
				"message": map[string]any{
					"content": []map[string]any{
						{"type": "text", "text": reply},
					},
				},
			})
			writeJSON(map[string]any{
				"type":           "result",
				"subtype":        "success",
				"session_id":     "claude-sess-1",
				"result":         reply,
				"total_cost_usd": 0.002,
			})
		}

	case "codex":
		turn := 0
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return
			}
			var msg map[string]any
			if json.Unmarshal(line, &msg) != nil {
				continue
			}
			method, _ := msg["method"].(string)
			id := msg["id"]
			switch method {
			case "initialize":
				writeJSON(map[string]any{"id": id, "result": map[string]any{"serverInfo": map[string]any{"name": "codex-mock"}}})
			case "initialized":
				continue
			case "thread/start":
				writeJSON(map[string]any{"id": id, "result": map[string]any{"threadId": "codex-thread-42"}})
			case "turn/start":
				turn++
				turnID := fmt.Sprintf("turn-%d", turn)
				writeJSON(map[string]any{"id": id, "result": map[string]any{"turnId": turnID}})
				// Server-initiated approval request on turn 1.
				if turn == 1 {
					writeJSON(map[string]any{
						"id":     9001,
						"method": "execCommandApproval",
						"params": map[string]any{"command": "git status"},
					})
					respLine, err := reader.ReadBytes('\n')
					if err != nil {
						return
					}
					var approvalResp map[string]any
					_ = json.Unmarshal(respLine, &approvalResp)
					decision := ""
					if r, _ := approvalResp["result"].(map[string]any); r != nil {
						decision, _ = r["decision"].(string)
					}
					writeJSON(map[string]any{
						"method": "item/agentMessage/delta",
						"params": map[string]any{"delta": "approval=" + decision + " "},
					})
				}
				params, _ := msg["params"].(map[string]any)
				prompt := ""
				if inputs, _ := params["input"].([]any); len(inputs) > 0 {
					if first, _ := inputs[0].(map[string]any); first != nil {
						prompt, _ = first["text"].(string)
					}
				}
				writeJSON(map[string]any{
					"method": "item/agentMessage/delta",
					"params": map[string]any{"delta": fmt.Sprintf("codex-turn-%d:%s", turn, prompt)},
				})
				writeJSON(map[string]any{
					"method": "turn/completed",
					"params": map[string]any{"turnId": turnID, "status": "completed"},
				})
			case "turn/interrupt":
				writeJSON(map[string]any{"id": id, "result": map[string]any{"interrupted": true}})
			}
		}

	case "pi":
		turn := 0
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return
			}
			var msg map[string]any
			if json.Unmarshal(line, &msg) != nil {
				continue
			}
			typ, _ := msg["type"].(string)
			id, _ := msg["id"].(string)
			switch typ {
			case "prompt":
				prompt, _ := msg["message"].(string)
				if prompt == "/handled" {
					writeJSON(map[string]any{
						"id": id, "type": "response", "command": "prompt", "success": true,
						"data": map[string]any{"disposition": "handled"},
					})
					continue
				}
				turn++
				writeJSON(map[string]any{
					"id": id, "type": "response", "command": "prompt", "success": true,
					"data": map[string]any{"disposition": "started"},
				})
				if turn == 1 {
					writeJSON(map[string]any{
						"type":   "extension_ui_request",
						"id":     "ui-1",
						"method": "confirm",
						"title":  "Run tool?",
					})
					_, _ = reader.ReadBytes('\n')
				}
				reply := fmt.Sprintf("pi-turn-%d:%s", turn, prompt)
				writeJSON(map[string]any{
					"type": "message_update",
					"assistantMessageEvent": map[string]any{
						"type":  "text_delta",
						"delta": reply,
					},
				})
				writeJSON(map[string]any{
					"type":      "agent_end",
					"sessionId": "pi-sess-9",
					"messages": []map[string]any{
						{"role": "assistant", "content": reply},
					},
				})
				writeJSON(map[string]any{"type": "agent_settled", "sessionId": "pi-sess-9"})
			case "abort":
				writeJSON(map[string]any{"id": id, "type": "response", "command": "abort", "success": true})
			}
		}
	}
}

func writeMockWrapper(t *testing.T) string {
	t.Helper()
	wrapper := filepath.Join(t.TempDir(), "mock-agent.sh")
	script := fmt.Sprintf("#!/bin/sh\nexec %q -test.run=^TestHelperDaemonProcess$ -- \"$@\"\n", os.Args[0])
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return wrapper
}

func mockDriverOpts(t *testing.T, mode string, policy ApprovalPolicy) SessionOptions {
	t.Helper()
	return SessionOptions{
		Binary:         writeMockWrapper(t),
		Env:            []string{"WATER_MOCK_DAEMON=" + mode},
		ApprovalPolicy: policy,
	}
}

func TestClaudeDriverNativeStreamJSON(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var events []Event
	opts := mockDriverOpts(t, "claude", ApprovalAutoApprove)
	opts.OnEvent = func(ev Event) { events = append(events, ev) }

	sess, err := (ClaudeDriver{}).Start(ctx, opts)
	if err != nil {
		t.Fatalf("start claude: %v", err)
	}
	defer sess.Close()

	r1, err := sess.SendTurn(ctx, "hello")
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if r1.Text != "claude-turn-1:hello" {
		t.Fatalf("unexpected turn 1 text: %q", r1.Text)
	}
	if sess.SessionID() != "claude-sess-1" {
		t.Fatalf("unexpected session_id: %q", sess.SessionID())
	}

	r2, err := sess.SendTurn(ctx, "follow-up")
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	if r2.Text != "claude-turn-2:follow-up" {
		t.Fatalf("unexpected turn 2 text: %q", r2.Text)
	}
	if err := sess.Interrupt(ctx); err != nil {
		t.Fatalf("interrupt: %v", err)
	}
	if len(events) == 0 {
		t.Fatal("expected structured events from claude stream-json")
	}
}

func TestCodexDriverNativeAppServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	opts := mockDriverOpts(t, "codex", ApprovalAutoApprove)
	sess, err := (CodexDriver{}).Start(ctx, opts)
	if err != nil {
		t.Fatalf("start codex: %v", err)
	}
	defer sess.Close()

	if sess.SessionID() != "codex-thread-42" {
		t.Fatalf("unexpected thread_id: %q", sess.SessionID())
	}
	r1, err := sess.SendTurn(ctx, "refactor")
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if !strings.Contains(r1.Text, "approval=accept") || !strings.Contains(r1.Text, "codex-turn-1:refactor") {
		t.Fatalf("unexpected turn 1 text: %q", r1.Text)
	}
	r2, err := sess.SendTurn(ctx, "test")
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	if r2.Text != "codex-turn-2:test" {
		t.Fatalf("unexpected turn 2 text: %q", r2.Text)
	}
	if err := sess.Interrupt(ctx); err != nil {
		t.Fatalf("interrupt: %v", err)
	}
}

func TestPiDriverNativeRPC(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	opts := mockDriverOpts(t, "pi", ApprovalAutoApprove)
	sess, err := (PiDriver{}).Start(ctx, opts)
	if err != nil {
		t.Fatalf("start pi: %v", err)
	}
	defer sess.Close()

	r1, err := sess.SendTurn(ctx, "inspect")
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if r1.Text != "pi-turn-1:inspect" {
		t.Fatalf("unexpected turn 1 text: %q", r1.Text)
	}
	if sess.SessionID() != "pi-sess-9" {
		t.Fatalf("unexpected pi session_id: %q", sess.SessionID())
	}
	// Verify disposition="handled" returns immediately without hanging for agent_settled.
	r2, err := sess.SendTurn(ctx, "/handled")
	if err != nil {
		t.Fatalf("handled turn: %v", err)
	}
	if r2.Metadata["disposition"] != "handled" {
		t.Fatalf("expected disposition=handled, got %#v", r2.Metadata)
	}
	if err := sess.Interrupt(ctx); err != nil {
		t.Fatalf("abort: %v", err)
	}
}

func TestWorktreeAndManagerLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	repoDir := t.TempDir()
	runGitCmd := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	runGitCmd("init")
	runGitCmd("config", "user.email", "test@example.com")
	runGitCmd("config", "user.name", "Water Test")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd("add", "README.md")
	runGitCmd("commit", "-m", "initial")

	mgr := NewManager()
	defer mgr.Close()
	// Register a mock-wrapped Pi driver that passes WATER_MOCK_DAEMON=pi.
	mgr.RegisterDriver(mockEnvDriver{inner: PiDriver{}, mode: "pi"})

	snap, err := mgr.Spawn(ctx, SpawnRequest{
		Agent:          "pi",
		Binary:         writeMockWrapper(t),
		CWD:            repoDir,
		Worktree:       true,
		WorktreeBranch: "feat/orch-test",
		Prompt:         "first task",
		Wait:           true,
		TimeoutMS:      5000,
	})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	if snap.Worktree == nil || snap.Worktree.Branch != "feat/orch-test" {
		t.Fatalf("expected worktree, got %#v", snap.Worktree)
	}
	if snap.LastOutput != "pi-turn-1:first task" {
		t.Fatalf("unexpected output: %q", snap.LastOutput)
	}

	wts, err := ListWorktrees(ctx, repoDir)
	if err != nil || len(wts) < 2 {
		t.Fatalf("expected >=2 worktrees, got %d (err=%v)", len(wts), err)
	}

	snap2, err := mgr.Send(ctx, snap.ID, "second task", true, 5*time.Second)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if snap2.LastOutput != "pi-turn-2:second task" || snap2.TurnCount != 2 {
		t.Fatalf("unexpected turn 2 snapshot: %#v", snap2)
	}

	if _, err := mgr.Stop(ctx, snap.ID, true); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if _, err := os.Stat(snap.Worktree.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree %s to be removed", snap.Worktree.Path)
	}
}

type mockEnvDriver struct {
	inner Driver
	mode  string
}

func (d mockEnvDriver) Kind() AgentKind { return d.inner.Kind() }

func (d mockEnvDriver) Start(ctx context.Context, opts SessionOptions) (Session, error) {
	opts.Env = append(opts.Env, "WATER_MOCK_DAEMON="+d.mode)
	return d.inner.Start(ctx, opts)
}
