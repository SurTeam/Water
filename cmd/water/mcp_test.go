package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goagent"
)

func TestMCPServerInitializeListAndFullWaterControlParity(t *testing.T) {
	withCLIServer(t, func(socket string) {
		// Start with empty default socket to also verify per-call socket override (SSH remote workflow).
		srv := newMCPServer("")
		defer srv.Close()

		var reqs strings.Builder
		reqs.WriteString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","clientInfo":{"name":"test","version":"1.0"}}}` + "\n")
		reqs.WriteString(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")
		reqs.WriteString(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n")
		reqs.WriteString(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"water_ping","arguments":{"socket":` + mustJSON(socket) + `}}}` + "\n")
		reqs.WriteString(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"water_server_info","arguments":{"socket":` + mustJSON(socket) + `}}}` + "\n")
		reqs.WriteString(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"water_connections_list","arguments":{"socket":` + mustJSON(socket) + `}}}` + "\n")
		reqs.WriteString(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"water_state_dump","arguments":{"socket":` + mustJSON(socket) + `}}}` + "\n")
		reqs.WriteString(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"water_debug_memory","arguments":{"socket":` + mustJSON(socket) + `}}}` + "\n")
		reqs.WriteString(`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"water_agent_profiles","arguments":{"socket":` + mustJSON(socket) + `,"action":"list"}}}` + "\n")
		reqs.WriteString(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"water_workspace","arguments":{"socket":` + mustJSON(socket) + `,"action":"list"}}}` + "\n")

		var out bytes.Buffer
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.ServeStdio(ctx, strings.NewReader(reqs.String()), &out); err != nil {
			t.Fatalf("ServeStdio: %v", err)
		}

		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) != 9 {
			t.Fatalf("expected 9 responses, got %d:\n%s", len(lines), out.String())
		}

		// Verify tools/list covers all bidirectional CLI <-> MCP tool groups.
		requiredTools := []string{
			"water_ping", "water_info", "water_server_info", "water_connections_list",
			"water_state_dump", "water_debug_memory", "water_debug_metrics",
			"water_server_web", "water_server_shutdown",
			"water_workspace", "water_tab", "water_pane_split", "water_pane_focus",
			"water_pane_resize", "water_pane_manage", "water_pane_execute",
			"water_pane_content", "water_pane_input", "water_surface_replace",
			"water_terminal_spawn", "water_terminal_send", "water_terminal_contains",
			"water_terminal_wait_exit", "water_terminal_snapshot", "water_terminal_resize",
			"water_terminal_scroll", "water_ui_state", "water_ui_content", "water_ui_key",
			"water_ui_click", "water_ui_drag", "water_ui_wheel", "water_ui_menu",
			"water_ui_screenshot", "water_agent_profiles", "water_operation",
			"water_scenario_run", "water_agent_spawn", "water_agent_send",
			"water_agent_wait", "water_agent_read", "water_agent_list",
			"water_agent_interrupt", "water_agent_stop", "water_worktree_create",
			"water_worktree_list", "water_worktree_remove",
		}
		for _, tool := range requiredTools {
			if !strings.Contains(lines[1], `"`+tool+`"`) {
				t.Fatalf("tools/list missing %q", tool)
			}
		}

		// Verify all live server tool calls (ids 3..9) succeeded without isError.
		for idx := 2; idx < len(lines); idx++ {
			var resp struct {
				Result struct {
					IsError bool `json:"isError"`
				} `json:"result"`
			}
			if err := json.Unmarshal([]byte(lines[idx]), &resp); err != nil || resp.Result.IsError {
				t.Fatalf("tool call #%d failed: %s", idx+1, lines[idx])
			}
		}
	})
}

func TestMCPServerAgentOrchestrationFlow(t *testing.T) {
	srv := newMCPServer("")
	defer srv.Close()
	srv.orchestrator.RegisterDriver(fakeMCPDriver{})

	var reqs strings.Builder
	reqs.WriteString(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"water_agent_spawn","arguments":{"agent":"codex","prompt":"check build","wait":true}}}` + "\n")
	reqs.WriteString(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"water_agent_list","arguments":{}}}` + "\n")

	var out bytes.Buffer
	if err := srv.ServeStdio(context.Background(), strings.NewReader(reqs.String()), &out); err != nil {
		t.Fatalf("ServeStdio: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 responses, got %d", len(lines))
	}
	if !strings.Contains(lines[0], "fake-codex:check build") {
		t.Fatalf("expected fake codex output in spawn response: %s", lines[0])
	}
	var listEnvelope struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listEnvelope); err != nil || listEnvelope.Result.IsError || len(listEnvelope.Result.Content) == 0 {
		t.Fatalf("invalid list response: %s", lines[1])
	}
	if !strings.Contains(listEnvelope.Result.Content[0].Text, `"agent": "codex"`) {
		t.Fatalf("expected codex session in list response: %s", listEnvelope.Result.Content[0].Text)
	}
}

func TestMCPServerStopsPromptlyOnContextCancel(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	defer pr.Close()

	srv := newMCPServer("")
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.ServeStdio(ctx, pr, io.Discard)
	}()

	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("ServeStdio blocked on stdin after context cancel (Ctrl+C/SIGTERM regression)")
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

type fakeMCPDriver struct{}

func (fakeMCPDriver) Kind() goagent.AgentKind { return goagent.AgentCodex }

func (fakeMCPDriver) Start(_ context.Context, _ goagent.SessionOptions) (goagent.Session, error) {
	return &fakeMCPSession{}, nil
}

type fakeMCPSession struct{}

func (*fakeMCPSession) Kind() goagent.AgentKind { return goagent.AgentCodex }
func (*fakeMCPSession) SessionID() string       { return "fake-thread-1" }
func (*fakeMCPSession) SendTurn(_ context.Context, prompt string) (goagent.TurnResult, error) {
	return goagent.TurnResult{
		TurnIndex: 1,
		Prompt:    prompt,
		Text:      "fake-codex:" + prompt,
		SessionID: "fake-thread-1",
	}, nil
}
func (*fakeMCPSession) Interrupt(_ context.Context) error { return nil }
func (*fakeMCPSession) Close() error                      { return nil }
