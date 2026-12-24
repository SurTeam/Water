package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/SurTeam/Water/internal/goagent"
	"github.com/SurTeam/Water/internal/gobuild"
	"github.com/SurTeam/Water/internal/goclient"
	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/SurTeam/Water/internal/govt"
	"github.com/google/uuid"
)

const (
	mcpProtocolVersion = "2025-11-25"
	mcpMaxLineBytes    = 16 * 1024 * 1024
)

func runMCP(args []string) error {
	flags := flag.NewFlagSet("water mcp", flag.ContinueOnError)
	socket := flags.String("socket", os.Getenv("WATER_CONTROL_SOCKET"), "Water server control socket")
	configPath := flags.String("config", goconfig.ConfiguredLoadPath(buildVariant), "configuration path")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected mcp arguments: %v", flags.Args())
	}
	resolvedSocket := *socket
	if resolvedSocket == "" {
		if cfg, err := goconfig.Load(*configPath); err == nil {
			resolvedSocket = resolveControlSocket(cfg)
		}
	}

	srv := newMCPServer(resolvedSocket)
	defer srv.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := srv.ServeStdio(ctx, os.Stdin, os.Stdout); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

type mcpServer struct {
	defaultSocket string
	client        *goclient.Client
	orchestrator  *goagent.Manager
	writeMu       sync.Mutex
}

func newMCPServer(socketPath string) *mcpServer {
	trimmed := strings.TrimSpace(socketPath)
	var client *goclient.Client
	if trimmed != "" {
		client = goclient.New(trimmed)
	}
	return &mcpServer{
		defaultSocket: trimmed,
		client:        client,
		orchestrator:  goagent.NewManager(),
	}
}

func (s *mcpServer) Close() {
	if s.orchestrator != nil {
		s.orchestrator.Close()
	}
}

// resolveClient returns a Water control client for overrideSocket if provided,
// otherwise the server's default configured socket (supporting SSH forwarded sockets).
func (s *mcpServer) resolveClient(overrideSocket string) (*goclient.Client, string, error) {
	if p := strings.TrimSpace(overrideSocket); p != "" {
		return goclient.New(p), p, nil
	}
	if s.client != nil {
		return s.client, s.defaultSocket, nil
	}
	return nil, "", errors.New("no Water server socket configured (pass socket or launch water mcp with --socket)")
}

type mcpRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpRPCError    `json:"error,omitempty"`
}

type mcpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type mcpReadResult struct {
	line []byte
	err  error
}

func (s *mcpServer) ServeStdio(ctx context.Context, r io.Reader, w io.Writer) error {
	reader := bufio.NewReaderSize(r, 64*1024)
	lines := make(chan mcpReadResult, 1)
	go func() {
		defer close(lines)
		for {
			line, err := reader.ReadBytes('\n')
			select {
			case lines <- mcpReadResult{line: line, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case res, ok := <-lines:
			if !ok {
				return nil
			}
			if len(res.line) > mcpMaxLineBytes {
				return fmt.Errorf("mcp frame exceeded %d bytes", mcpMaxLineBytes)
			}
			trimmed := bytes.TrimSpace(res.line)
			if len(trimmed) > 0 {
				var req mcpRPCRequest
				if unmarshalErr := json.Unmarshal(trimmed, &req); unmarshalErr != nil {
					_ = s.writeResponse(w, mcpRPCResponse{
						JSONRPC: "2.0",
						ID:      json.RawMessage("null"),
						Error:   &mcpRPCError{Code: -32700, Message: "parse error: " + unmarshalErr.Error()},
					})
				} else if resp := s.handleRequest(ctx, req); resp != nil {
					if writeErr := s.writeResponse(w, *resp); writeErr != nil {
						return writeErr
					}
				}
			}
			if res.err != nil {
				if errors.Is(res.err, io.EOF) {
					return nil
				}
				return res.err
			}
		}
	}
}

func (s *mcpServer) writeResponse(w io.Writer, resp mcpRPCResponse) error {
	data, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = w.Write(data)
	return err
}

func (s *mcpServer) handleRequest(ctx context.Context, req mcpRPCRequest) *mcpRPCResponse {
	isNotification := len(bytes.TrimSpace(req.ID)) == 0 || string(bytes.TrimSpace(req.ID)) == "null"

	switch req.Method {
	case "initialize":
		return &mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": mcpProtocolVersion,
				"capabilities": map[string]any{
					"tools": map[string]any{"listChanged": false},
				},
				"serverInfo": map[string]any{
					"name":    "water-mcp",
					"version": gobuild.Version,
				},
			},
		}
	case "notifications/initialized", "notifications/cancelled":
		return nil
	case "ping":
		if isNotification {
			return nil
		}
		return &mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return &mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": s.toolDefinitions()},
		}
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return &mcpRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &mcpRPCError{Code: -32602, Message: "invalid tools/call params: " + err.Error()},
			}
		}
		out, callErr := s.callTool(ctx, params.Name, params.Arguments)
		if callErr != nil {
			return &mcpRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  mcpToolTextResult(callErr.Error(), true),
			}
		}
		encoded, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return &mcpRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  mcpToolTextResult(err.Error(), true),
			}
		}
		return &mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  mcpToolTextResult(string(encoded), false),
		}
	default:
		if isNotification {
			return nil
		}
		return &mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &mcpRPCError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)},
		}
	}
}

func mcpToolTextResult(text string, isError bool) map[string]any {
	return map[string]any{
		"content": []map[string]any{
			{"type": "text", "text": text},
		},
		"isError": isError,
	}
}

func mcpSocketSchema() map[string]any {
	return map[string]any{
		"type":        "string",
		"description": "Optional Water control socket override (e.g. a remote SSH forwarded socket from water_connections_list)",
	}
}

func (s *mcpServer) toolDefinitions() []mcpToolDefinition {
	return []mcpToolDefinition{
		// --- Introspection, Connection & Server ---
		{
			Name:        "water_ping",
			Description: "Ping a Water server control socket (equivalent to `water ctl ping`).",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"socket": mcpSocketSchema()}},
		},
		{
			Name:        "water_info",
			Description: "Return combined Water client and server version/capability metadata (equivalent to `water ctl info`).",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"socket": mcpSocketSchema()}},
		},
		{
			Name:        "water_server_info",
			Description: "Inspect Water server build variant, protocol version, capabilities, and instance metadata (equivalent to `water ctl server info`).",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"socket": mcpSocketSchema()}},
		},
		{
			Name:        "water_connections_list",
			Description: "List active local and remote SSH Water connections and their local forward sockets (equivalent to `water ctl connections list`).",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"socket": mcpSocketSchema()}},
		},
		{
			Name:        "water_state_dump",
			Description: "Dump Water workspaces, tabs, pane trees, active selections, and recognized PTY agents (equivalent to `water ctl state`).",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"socket": mcpSocketSchema()}},
		},
		{
			Name:        "water_debug_memory",
			Description: "Inspect Water server memory usage and terminal replay retention (equivalent to `water ctl debug memory`).",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"socket": mcpSocketSchema()}},
		},
		{
			Name:        "water_debug_metrics",
			Description: "Inspect Water server runtime metrics (equivalent to `water ctl debug metrics`).",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"socket": mcpSocketSchema()}},
		},
		{
			Name:        "water_server_web",
			Description: "Inspect or control Water's built-in Web access service (equivalent to `water ctl server web ...`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"socket":         mcpSocketSchema(),
					"action":         map[string]any{"type": "string", "enum": []string{"status", "start", "stop", "pair", "cancel", "devices", "revoke", "configure"}},
					"id":             map[string]any{"type": "string", "description": "Invitation UUID (cancel) or device UUID (revoke)"},
					"listen_address": map[string]any{"type": "string"},
					"listen_port":    map[string]any{"type": "integer"},
					"tls":            map[string]any{"type": "boolean"},
					"cert":           map[string]any{"type": "string"},
					"key":            map[string]any{"type": "string"},
					"enabled":        map[string]any{"type": "boolean"},
					"url":            map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "water_server_shutdown",
			Description: "Request graceful shutdown of an owned Water server (equivalent to `water ctl server shutdown`). Never call on a user's active server without explicit authorization.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"socket": mcpSocketSchema()}},
		},

		// --- Workspace / Tab / Pane / Surface ---
		{
			Name:        "water_workspace",
			Description: "List, create, activate, rename, reorder, or close Water workspaces (equivalent to `water ctl workspace ...`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"socket":       mcpSocketSchema(),
					"action":       map[string]any{"type": "string", "enum": []string{"list", "new", "activate", "rename", "reorder", "close"}},
					"workspace_id": map[string]any{"type": "string"},
					"title":        map[string]any{"type": "string"},
					"index":        map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "water_tab",
			Description: "Create, activate, rename, move, or close Water tabs (equivalent to `water ctl tab ...`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"socket":       mcpSocketSchema(),
					"action":       map[string]any{"type": "string", "enum": []string{"new", "activate", "rename", "move_to_workspace", "close"}},
					"tab_id":       map[string]any{"type": "string"},
					"workspace_id": map[string]any{"type": "string"},
					"title":        map[string]any{"type": "string"},
					"index":        map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "water_pane_split",
			Description: "Split a Water pane left, right, up, or down (equivalent to `water ctl pane split`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"direction"},
				"properties": map[string]any{
					"socket":    mcpSocketSchema(),
					"direction": map[string]any{"type": "string", "enum": []string{"left", "right", "up", "down"}},
					"pane_id":   map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "water_pane_focus",
			Description: "Focus a Water pane by pane_id or direction (equivalent to `water ctl pane focus`).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"socket":    mcpSocketSchema(),
					"pane_id":   map[string]any{"type": "string"},
					"direction": map[string]any{"type": "string", "enum": []string{"left", "right", "up", "down"}},
				},
			},
		},
		{
			Name:        "water_pane_resize",
			Description: "Resize a pane or split ratio (equivalent to `water ctl pane resize` and `pane resize-split`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"ratio"},
				"properties": map[string]any{
					"socket":  mcpSocketSchema(),
					"pane_id": map[string]any{"type": "string"},
					"tab_id":  map[string]any{"type": "string", "description": "When set, performs pane.resize_split on this tab"},
					"path":    map[string]any{"type": "array", "items": map[string]any{"type": "boolean"}},
					"ratio":   map[string]any{"type": "number"},
				},
			},
		},
		{
			Name:        "water_pane_manage",
			Description: "Rename agent label, move pane to another workspace, promote pane to tab, or close a pane.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"socket":       mcpSocketSchema(),
					"action":       map[string]any{"type": "string", "enum": []string{"rename_agent", "move_to_workspace", "promote_to_tab", "close"}},
					"pane_id":      map[string]any{"type": "string"},
					"workspace_id": map[string]any{"type": "string"},
					"label":        map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "water_pane_execute",
			Description: "Execute a command synchronously in an idle Water shell pane (local or SSH-forwarded) and return rendered terminal text and exit code (equivalent to `water ctl pane execute`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"pane_id", "command"},
				"properties": map[string]any{
					"socket":     mcpSocketSchema(),
					"pane_id":    map[string]any{"type": "string"},
					"command":    map[string]any{"type": "string"},
					"timeout_ms": map[string]any{"type": "integer"},
					"max_rows":   map[string]any{"type": "integer"},
					"max_bytes":  map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "water_pane_content",
			Description: "Read rendered terminal screen text from a Water pane (equivalent to `water ctl pane content`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"pane_id"},
				"properties": map[string]any{
					"socket":  mcpSocketSchema(),
					"pane_id": map[string]any{"type": "string"},
					"row":     map[string]any{"type": "integer"},
					"rows":    map[string]any{"type": "integer"},
					"column":  map[string]any{"type": "integer"},
					"columns": map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "water_pane_input",
			Description: "Send text input to a Water pane (equivalent to `water ctl pane input`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"pane_id", "text"},
				"properties": map[string]any{
					"socket":  mcpSocketSchema(),
					"pane_id": map[string]any{"type": "string"},
					"text":    map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "water_surface_replace",
			Description: "Replace a pane surface with an empty surface (equivalent to `water ctl surface replace --empty`).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"socket":  mcpSocketSchema(),
					"pane_id": map[string]any{"type": "string"},
				},
			},
		},

		// --- Terminal ---
		{
			Name:        "water_terminal_spawn",
			Description: "Spawn a terminal process in a Water pane (equivalent to `water ctl terminal spawn`).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"socket":  mcpSocketSchema(),
					"pane_id": map[string]any{"type": "string"},
					"program": map[string]any{"type": "string"},
					"args":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"columns": map[string]any{"type": "integer"},
					"lines":   map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "water_terminal_send",
			Description: "Send text or hex bytes to a Water terminal (equivalent to `water ctl terminal send` and `terminal send-bytes`).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"socket":      mcpSocketSchema(),
					"terminal_id": map[string]any{"type": "string"},
					"pane_id":     map[string]any{"type": "string"},
					"text":        map[string]any{"type": "string"},
					"hex":         map[string]any{"type": "string", "description": "Hexadecimal bytes (e.g. '03' for Ctrl-C)"},
				},
			},
		},
		{
			Name:        "water_terminal_contains",
			Description: "Wait until a Water terminal's output contains specific text (equivalent to `water ctl terminal contains`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"terminal_id", "text"},
				"properties": map[string]any{
					"socket":      mcpSocketSchema(),
					"terminal_id": map[string]any{"type": "string"},
					"text":        map[string]any{"type": "string"},
					"timeout_ms":  map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "water_terminal_wait_exit",
			Description: "Wait for a Water terminal process to exit (equivalent to `water ctl terminal wait-exit`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"terminal_id"},
				"properties": map[string]any{
					"socket":      mcpSocketSchema(),
					"terminal_id": map[string]any{"type": "string"},
					"timeout_ms":  map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "water_terminal_snapshot",
			Description: "Fetch raw terminal replay snapshot metadata and events (equivalent to `water ctl terminal snapshot`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"terminal_id"},
				"properties": map[string]any{
					"socket":      mcpSocketSchema(),
					"terminal_id": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "water_terminal_resize",
			Description: "Resize a Water terminal (equivalent to `water ctl terminal resize`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"columns", "lines"},
				"properties": map[string]any{
					"socket":      mcpSocketSchema(),
					"terminal_id": map[string]any{"type": "string"},
					"pane_id":     map[string]any{"type": "string"},
					"columns":     map[string]any{"type": "integer"},
					"lines":       map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "water_terminal_scroll",
			Description: "Scroll a Water terminal viewport (equivalent to `water ctl terminal scroll`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"lines"},
				"properties": map[string]any{
					"socket":      mcpSocketSchema(),
					"terminal_id": map[string]any{"type": "string"},
					"pane_id":     map[string]any{"type": "string"},
					"lines":       map[string]any{"type": "integer"},
				},
			},
		},

		// --- GUI / UI ---
		{
			Name:        "water_ui_state",
			Description: "Inspect Water GUI window state, layout, sidebar agents, and automation hits (equivalent to `water ctl ui state`).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"socket":    mcpSocketSchema(),
					"window_id": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "water_ui_content",
			Description: "Read GUI client viewport or retained scrollback history for a pane (equivalent to `water ctl ui content`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"pane_id"},
				"properties": map[string]any{
					"socket":    mcpSocketSchema(),
					"window_id": map[string]any{"type": "string"},
					"pane_id":   map[string]any{"type": "string"},
					"start_row": map[string]any{"type": "integer"},
					"rows":      map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "water_ui_key",
			Description: "Dispatch a keystroke through the Water GUI input handler (equivalent to `water ctl ui key`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"keystroke"},
				"properties": map[string]any{
					"socket":    mcpSocketSchema(),
					"window_id": map[string]any{"type": "string"},
					"keystroke": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "water_ui_click",
			Description: "Dispatch a click at window-local coordinates in the Water GUI (equivalent to `water ctl ui click`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"x", "y"},
				"properties": map[string]any{
					"socket":      mcpSocketSchema(),
					"window_id":   map[string]any{"type": "string"},
					"x":           map[string]any{"type": "number"},
					"y":           map[string]any{"type": "number"},
					"click_count": map[string]any{"type": "integer"},
					"shift":       map[string]any{"type": "boolean"},
				},
			},
		},
		{
			Name:        "water_ui_drag",
			Description: "Dispatch a pointer drag in the Water GUI (equivalent to `water ctl ui drag`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"x", "y", "to_x", "to_y"},
				"properties": map[string]any{
					"socket":    mcpSocketSchema(),
					"window_id": map[string]any{"type": "string"},
					"x":         map[string]any{"type": "number"},
					"y":         map[string]any{"type": "number"},
					"to_x":      map[string]any{"type": "number"},
					"to_y":      map[string]any{"type": "number"},
				},
			},
		},
		{
			Name:        "water_ui_wheel",
			Description: "Dispatch a scroll wheel event in the Water GUI (equivalent to `water ctl ui wheel`).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"socket":    mcpSocketSchema(),
					"window_id": map[string]any{"type": "string"},
					"x":         map[string]any{"type": "number"},
					"y":         map[string]any{"type": "number"},
					"dx":        map[string]any{"type": "number"},
					"dy":        map[string]any{"type": "number"},
				},
			},
		},
		{
			Name:        "water_ui_menu",
			Description: "Invoke a native Water GUI menu action (equivalent to `water ctl ui menu`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"socket":    mcpSocketSchema(),
					"window_id": map[string]any{"type": "string"},
					"action":    map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "water_ui_screenshot",
			Description: "Capture the real rendered Water GUI window to a PNG file (equivalent to `water ctl ui screenshot`).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"socket":    mcpSocketSchema(),
					"window_id": map[string]any{"type": "string"},
					"output":    map[string]any{"type": "string"},
				},
			},
		},

		// --- Agent Recognition Profiles ---
		{
			Name:        "water_agent_profiles",
			Description: "List, export, configure, or test Water's PTY agent recognition profiles (equivalent to `water ctl agent list|export|configure|test`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"socket":      mcpSocketSchema(),
					"action":      map[string]any{"type": "string", "enum": []string{"list", "export", "configure", "test"}},
					"pane_id":     map[string]any{"type": "string"},
					"terminal_id": map[string]any{"type": "string"},
					"file":        map[string]any{"type": "string", "description": "Path to an agents.json config file"},
				},
			},
		},

		// --- Operations & Scenarios ---
		{
			Name:        "water_operation",
			Description: "Inspect or wait for an async Water server operation (equivalent to `water ctl operation get|wait`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action", "operation_id"},
				"properties": map[string]any{
					"socket":       mcpSocketSchema(),
					"action":       map[string]any{"type": "string", "enum": []string{"get", "wait"}},
					"operation_id": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "water_scenario_run",
			Description: "Run a Water JSON scenario test file against a Water server (equivalent to `water ctl scenario run`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"path"},
				"properties": map[string]any{
					"socket": mcpSocketSchema(),
					"path":   map[string]any{"type": "string"},
				},
			},
		},

		// --- Native Daemon Agent Orchestration ---
		{
			Name:        "water_agent_spawn",
			Description: "Spawn a coding agent (claude, codex, or pi) using its native daemon/RPC protocol (Claude stream-json, Codex app-server, Pi --mode rpc), optionally inside an isolated Git worktree and with an initial prompt.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"agent"},
				"properties": map[string]any{
					"agent":           map[string]any{"type": "string", "enum": []string{"claude", "codex", "pi"}},
					"binary":          map[string]any{"type": "string", "description": "Optional override binary path"},
					"cwd":             map[string]any{"type": "string", "description": "Working directory (or Git repo root when worktree=true)"},
					"model":           map[string]any{"type": "string"},
					"provider":        map[string]any{"type": "string", "description": "Provider name for Pi (--provider)"},
					"sandbox":         map[string]any{"type": "string", "description": "Codex sandbox policy (read-only, workspace-write, danger-full-access)"},
					"permission_mode": map[string]any{"type": "string", "description": "Claude permission mode (e.g. default, acceptEdits, plan)"},
					"mcp_config":      map[string]any{"type": "string", "description": "Optional MCP config path/JSON for Claude"},
					"approval_policy": map[string]any{"type": "string", "enum": []string{"deny", "auto_approve"}},
					"no_session":      map[string]any{"type": "boolean"},
					"worktree":        map[string]any{"type": "boolean", "description": "Create an isolated Git worktree before starting the agent"},
					"worktree_branch": map[string]any{"type": "string"},
					"worktree_path":   map[string]any{"type": "string"},
					"worktree_base":   map[string]any{"type": "string"},
					"prompt":          map[string]any{"type": "string", "description": "Optional initial prompt to run immediately"},
					"wait":            map[string]any{"type": "boolean", "description": "Wait for the initial prompt turn to settle before returning"},
					"timeout_ms":      map[string]any{"type": "integer", "description": "Optional turn timeout in milliseconds"},
				},
			},
		},
		{
			Name:        "water_agent_send",
			Description: "Send a follow-up prompt/turn to an existing orchestrated agent session (multi-turn or cross-agent handoff).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id", "prompt"},
				"properties": map[string]any{
					"id":         map[string]any{"type": "string"},
					"prompt":     map[string]any{"type": "string"},
					"wait":       map[string]any{"type": "boolean"},
					"timeout_ms": map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "water_agent_wait",
			Description: "Wait for an orchestrated agent session's active turn to settle.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id":         map[string]any{"type": "string"},
					"timeout_ms": map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "water_agent_read",
			Description: "Read structured state, turn history, latest output, and recent events of an orchestrated agent session.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id":          map[string]any{"type": "string"},
					"tail_events": map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "water_agent_list",
			Description: "List all active and completed orchestrated agent sessions.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "water_agent_interrupt",
			Description: "Interrupt an in-flight turn of an orchestrated agent using its native daemon protocol.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "water_agent_stop",
			Description: "Gracefully shut down an orchestrated agent session and optionally remove its Git worktree.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id":              map[string]any{"type": "string"},
					"remove_worktree": map[string]any{"type": "boolean"},
				},
			},
		},

		// --- Git Worktree ---
		{
			Name:        "water_worktree_create",
			Description: "Create an isolated Git worktree for parallel agent work (equivalent to `water ctl worktree create`).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"repo_dir": map[string]any{"type": "string"},
					"branch":   map[string]any{"type": "string"},
					"path":     map[string]any{"type": "string"},
					"base_ref": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "water_worktree_list",
			Description: "List Git worktrees in a repository (equivalent to `water ctl worktree list`).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"repo_dir": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "water_worktree_remove",
			Description: "Remove a Git worktree (equivalent to `water ctl worktree remove`).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"path"},
				"properties": map[string]any{
					"repo_dir": map[string]any{"type": "string"},
					"path":     map[string]any{"type": "string"},
					"force":    map[string]any{"type": "boolean"},
				},
			},
		},
	}
}

func (s *mcpServer) callTool(ctx context.Context, name string, rawArgs json.RawMessage) (any, error) {
	if len(bytes.TrimSpace(rawArgs)) == 0 {
		rawArgs = json.RawMessage(`{}`)
	}

	var base struct {
		Socket string `json:"socket"`
	}
	_ = json.Unmarshal(rawArgs, &base)

	switch name {
	// --- Introspection & Server ---
	case "water_ping":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var out any
		if err := client.Call("ping", map[string]any{}, &out); err != nil {
			return nil, err
		}
		return map[string]any{"pong": true, "server": out}, nil

	case "water_info":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var server any
		if err := client.Call("server.info", map[string]any{}, &server); err != nil {
			return nil, err
		}
		return map[string]any{"client": clientInfo(), "server": server}, nil

	case "water_server_info":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var out any
		if err := client.CallTimeout("server.inspect", nil, &out, time.Second); err != nil {
			if err := client.CallTimeout("server.info", nil, &out, time.Second); err != nil {
				return nil, err
			}
		}
		return out, nil

	case "water_connections_list":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var out any
		if err := client.Call("connection.list", map[string]any{}, &out); err != nil {
			return nil, err
		}
		return out, nil

	case "water_state_dump":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var out any
		if err := client.Call("state.dump", map[string]any{}, &out); err != nil {
			return nil, err
		}
		return out, nil

	case "water_debug_memory":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var out any
		if err := client.Call("debug.memory", map[string]any{}, &out); err != nil {
			return nil, err
		}
		return out, nil

	case "water_debug_metrics":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var out any
		if err := client.Call("debug.metrics", map[string]any{}, &out); err != nil {
			return nil, err
		}
		return out, nil

	case "water_server_web":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		return callMCPServerWeb(client, rawArgs)

	case "water_server_shutdown":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var out any
		if err := client.Call("server.shutdown", map[string]any{}, &out); err != nil {
			return nil, err
		}
		return map[string]any{"shutdown_requested": true}, nil

	// --- Workspace / Tab / Pane / Surface ---
	case "water_workspace":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		return callMCPWorkspace(client, rawArgs)

	case "water_tab":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		return callMCPTab(client, rawArgs)

	case "water_pane_split":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			Direction string `json:"direction"`
			PaneID    string `json:"pane_id"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		cmd := map[string]any{"type": "pane.split", "direction": p.Direction}
		if p.PaneID != "" {
			id, err := uuid.Parse(p.PaneID)
			if err != nil {
				return nil, fmt.Errorf("invalid pane_id: %w", err)
			}
			cmd["pane_id"] = id
		}
		return dispatchMCP(client, cmd)

	case "water_pane_focus":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			PaneID    string `json:"pane_id"`
			Direction string `json:"direction"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		cmd := map[string]any{"type": "pane.focus"}
		if p.PaneID != "" {
			id, err := uuid.Parse(p.PaneID)
			if err != nil {
				return nil, fmt.Errorf("invalid pane_id: %w", err)
			}
			cmd["pane_id"] = id
		}
		if p.Direction != "" {
			cmd["direction"] = p.Direction
		}
		return dispatchMCP(client, cmd)

	case "water_pane_resize":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			PaneID string  `json:"pane_id"`
			TabID  string  `json:"tab_id"`
			Path   []bool  `json:"path"`
			Ratio  float32 `json:"ratio"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		if p.TabID != "" {
			tabID, err := uuid.Parse(p.TabID)
			if err != nil {
				return nil, fmt.Errorf("invalid tab_id: %w", err)
			}
			return dispatchMCP(client, map[string]any{"type": "pane.resize_split", "tab_id": tabID, "path": p.Path, "ratio": p.Ratio})
		}
		cmd := map[string]any{"type": "pane.resize", "ratio": p.Ratio}
		if p.PaneID != "" {
			id, err := uuid.Parse(p.PaneID)
			if err != nil {
				return nil, fmt.Errorf("invalid pane_id: %w", err)
			}
			cmd["pane_id"] = id
		}
		return dispatchMCP(client, cmd)

	case "water_pane_manage":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		return callMCPPaneManage(client, rawArgs)

	case "water_pane_execute":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			PaneID    string `json:"pane_id"`
			Command   string `json:"command"`
			TimeoutMS int    `json:"timeout_ms"`
			MaxRows   int    `json:"max_rows"`
			MaxBytes  int    `json:"max_bytes"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		pid, err := uuid.Parse(p.PaneID)
		if err != nil {
			return nil, fmt.Errorf("invalid pane_id: %w", err)
		}
		timeout := p.TimeoutMS
		if timeout <= 0 {
			timeout = 30000
		}
		rows := p.MaxRows
		if rows <= 0 {
			rows = 256
		}
		maxBytes := p.MaxBytes
		if maxBytes <= 0 {
			maxBytes = 1048576
		}
		var out map[string]any
		if err := client.CallTimeout("pane.execute", map[string]any{
			"pane_id": pid, "command": p.Command, "timeout_ms": timeout,
			"max_rows": rows, "max_bytes": maxBytes,
		}, &out, time.Duration(timeout)*time.Millisecond+5*time.Second); err != nil {
			return nil, err
		}
		return out, nil

	case "water_pane_content":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			PaneID  string `json:"pane_id"`
			Row     int    `json:"row"`
			Rows    int    `json:"rows"`
			Column  int    `json:"column"`
			Columns int    `json:"columns"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		pid, err := uuid.Parse(p.PaneID)
		if err != nil {
			return nil, fmt.Errorf("invalid pane_id: %w", err)
		}
		return readMCPPaneContent(client, pid, p.Row, p.Rows, p.Column, p.Columns)

	case "water_pane_input":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			PaneID string `json:"pane_id"`
			Text   string `json:"text"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		pid, err := uuid.Parse(p.PaneID)
		if err != nil {
			return nil, fmt.Errorf("invalid pane_id: %w", err)
		}
		return dispatchMCP(client, map[string]any{"type": "terminal.send_text", "pane_id": pid, "text": p.Text})

	case "water_surface_replace":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			PaneID string `json:"pane_id"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		cmd := map[string]any{"type": "surface.replace", "kind": "empty"}
		if p.PaneID != "" {
			id, err := uuid.Parse(p.PaneID)
			if err != nil {
				return nil, fmt.Errorf("invalid pane_id: %w", err)
			}
			cmd["pane_id"] = id
		}
		return dispatchMCP(client, cmd)

	// --- Terminal ---
	case "water_terminal_spawn":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			PaneID  string   `json:"pane_id"`
			Program string   `json:"program"`
			Args    []string `json:"args"`
			Columns int      `json:"columns"`
			Lines   int      `json:"lines"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		if p.Columns <= 0 {
			p.Columns = 80
		}
		if p.Lines <= 0 {
			p.Lines = 24
		}
		if p.Program == "" {
			cfg, _, _ := goconfig.LoadDefault(buildVariant)
			p.Program = cfg.Shell.Program
			if len(p.Args) == 0 {
				p.Args = append([]string(nil), cfg.Shell.Args...)
			}
		}
		cmd := map[string]any{"type": "terminal.spawn", "columns": p.Columns, "lines": p.Lines, "program": p.Program, "args": p.Args}
		if p.PaneID != "" {
			id, err := uuid.Parse(p.PaneID)
			if err != nil {
				return nil, fmt.Errorf("invalid pane_id: %w", err)
			}
			cmd["pane_id"] = id
		}
		return dispatchMCP(client, cmd)

	case "water_terminal_send":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			TerminalID string `json:"terminal_id"`
			PaneID     string `json:"pane_id"`
			Text       string `json:"text"`
			Hex        string `json:"hex"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		cmd := map[string]any{}
		if p.TerminalID != "" {
			id, err := uuid.Parse(p.TerminalID)
			if err != nil {
				return nil, fmt.Errorf("invalid terminal_id: %w", err)
			}
			cmd["terminal_id"] = id
		}
		if p.PaneID != "" {
			id, err := uuid.Parse(p.PaneID)
			if err != nil {
				return nil, fmt.Errorf("invalid pane_id: %w", err)
			}
			cmd["pane_id"] = id
		}
		if p.Hex != "" {
			raw, err := parseHexBytes(p.Hex)
			if err != nil {
				return nil, err
			}
			ints := make([]int, len(raw))
			for i, b := range raw {
				ints[i] = int(b)
			}
			cmd["type"] = "terminal.send_bytes"
			cmd["bytes"] = ints
		} else if p.Text != "" {
			cmd["type"] = "terminal.send_text"
			cmd["text"] = p.Text
		} else {
			return nil, errors.New("water_terminal_send requires text or hex")
		}
		return dispatchMCP(client, cmd)

	case "water_terminal_contains":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			TerminalID string `json:"terminal_id"`
			Text       string `json:"text"`
			TimeoutMS  int    `json:"timeout_ms"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		id, err := uuid.Parse(p.TerminalID)
		if err != nil {
			return nil, fmt.Errorf("invalid terminal_id: %w", err)
		}
		if p.TimeoutMS <= 0 {
			p.TimeoutMS = 5000
		}
		var out any
		if err := client.Call("terminal.contains", map[string]any{"terminal_id": id, "text": p.Text, "timeout_ms": p.TimeoutMS}, &out); err != nil {
			return nil, err
		}
		return out, nil

	case "water_terminal_wait_exit":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			TerminalID string `json:"terminal_id"`
			TimeoutMS  int    `json:"timeout_ms"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		id, err := uuid.Parse(p.TerminalID)
		if err != nil {
			return nil, fmt.Errorf("invalid terminal_id: %w", err)
		}
		if p.TimeoutMS <= 0 {
			p.TimeoutMS = 5000
		}
		var out any
		if err := client.Call("terminal.wait_exit", map[string]any{"terminal_id": id, "timeout_ms": p.TimeoutMS}, &out); err != nil {
			return nil, err
		}
		return out, nil

	case "water_terminal_snapshot":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			TerminalID string `json:"terminal_id"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		id, err := uuid.Parse(p.TerminalID)
		if err != nil {
			return nil, fmt.Errorf("invalid terminal_id: %w", err)
		}
		var out any
		if err := client.Call("terminal.snapshot", map[string]any{"terminal_id": id}, &out); err != nil {
			return nil, err
		}
		return out, nil

	case "water_terminal_resize":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			TerminalID string `json:"terminal_id"`
			PaneID     string `json:"pane_id"`
			Columns    int    `json:"columns"`
			Lines      int    `json:"lines"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		cmd := map[string]any{"type": "terminal.resize", "columns": p.Columns, "lines": p.Lines, "cell_width": 0, "cell_height": 0}
		if p.TerminalID != "" {
			id, err := uuid.Parse(p.TerminalID)
			if err != nil {
				return nil, fmt.Errorf("invalid terminal_id: %w", err)
			}
			cmd["terminal_id"] = id
		}
		if p.PaneID != "" {
			id, err := uuid.Parse(p.PaneID)
			if err != nil {
				return nil, fmt.Errorf("invalid pane_id: %w", err)
			}
			cmd["pane_id"] = id
		}
		return dispatchMCP(client, cmd)

	case "water_terminal_scroll":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			TerminalID string `json:"terminal_id"`
			PaneID     string `json:"pane_id"`
			Lines      int    `json:"lines"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		cmd := map[string]any{"type": "terminal.scroll", "lines": p.Lines}
		if p.TerminalID != "" {
			id, err := uuid.Parse(p.TerminalID)
			if err != nil {
				return nil, fmt.Errorf("invalid terminal_id: %w", err)
			}
			cmd["terminal_id"] = id
		}
		if p.PaneID != "" {
			id, err := uuid.Parse(p.PaneID)
			if err != nil {
				return nil, fmt.Errorf("invalid pane_id: %w", err)
			}
			cmd["pane_id"] = id
		}
		return dispatchMCP(client, cmd)

	// --- GUI / UI ---
	case "water_ui_state", "water_ui_content", "water_ui_key", "water_ui_click", "water_ui_drag", "water_ui_wheel", "water_ui_menu", "water_ui_screenshot":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		return callMCPUI(client, name, rawArgs)

	// --- Agent Recognition Profiles ---
	case "water_agent_profiles":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		return callMCPAgentProfiles(client, rawArgs)

	// --- Operations & Scenarios ---
	case "water_operation":
		client, _, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			Action      string `json:"action"`
			OperationID string `json:"operation_id"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		id, err := uuid.Parse(p.OperationID)
		if err != nil {
			return nil, fmt.Errorf("invalid operation_id: %w", err)
		}
		method := "operation.get"
		if p.Action == "wait" {
			method = "operation.wait"
		} else if p.Action != "get" {
			return nil, fmt.Errorf("unknown operation action %q", p.Action)
		}
		var out any
		if err := client.Call(method, map[string]any{"operation_id": id}, &out); err != nil {
			return nil, err
		}
		return out, nil

	case "water_scenario_run":
		client, sock, err := s.resolveClient(base.Socket)
		if err != nil {
			return nil, err
		}
		var p struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		if err := runScenarioFile(cliContext{client: client, socket: sock}, p.Path); err != nil {
			return nil, err
		}
		return map[string]any{"scenario": p.Path, "passed": true}, nil

	// --- Native Daemon Agent Orchestration ---
	case "water_agent_spawn":
		var req goagent.SpawnRequest
		if err := json.Unmarshal(rawArgs, &req); err != nil {
			return nil, err
		}
		return s.orchestrator.Spawn(ctx, req)

	case "water_agent_send":
		var p struct {
			ID        string `json:"id"`
			Prompt    string `json:"prompt"`
			Wait      bool   `json:"wait"`
			TimeoutMS int    `json:"timeout_ms"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		return s.orchestrator.Send(ctx, p.ID, p.Prompt, p.Wait, time.Duration(p.TimeoutMS)*time.Millisecond)

	case "water_agent_wait":
		var p struct {
			ID        string `json:"id"`
			TimeoutMS int    `json:"timeout_ms"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		return s.orchestrator.Wait(ctx, p.ID, time.Duration(p.TimeoutMS)*time.Millisecond)

	case "water_agent_read":
		var p struct {
			ID         string `json:"id"`
			TailEvents int    `json:"tail_events"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		return s.orchestrator.Read(p.ID, p.TailEvents)

	case "water_agent_list":
		return map[string]any{"sessions": s.orchestrator.List()}, nil

	case "water_agent_interrupt":
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		if err := s.orchestrator.Interrupt(ctx, p.ID); err != nil {
			return nil, err
		}
		return map[string]any{"id": p.ID, "interrupted": true}, nil

	case "water_agent_stop":
		var p struct {
			ID             string `json:"id"`
			RemoveWorktree bool   `json:"remove_worktree"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		return s.orchestrator.Stop(ctx, p.ID, p.RemoveWorktree)

	// --- Git Worktree ---
	case "water_worktree_create":
		var p struct {
			RepoDir string `json:"repo_dir"`
			Branch  string `json:"branch"`
			Path    string `json:"path"`
			BaseRef string `json:"base_ref"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		return goagent.CreateWorktree(ctx, goagent.CreateWorktreeOptions{
			RepoDir: p.RepoDir,
			Branch:  p.Branch,
			Path:    p.Path,
			BaseRef: p.BaseRef,
		})

	case "water_worktree_list":
		var p struct {
			RepoDir string `json:"repo_dir"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		list, err := goagent.ListWorktrees(ctx, p.RepoDir)
		if err != nil {
			return nil, err
		}
		return map[string]any{"worktrees": list}, nil

	case "water_worktree_remove":
		var p struct {
			RepoDir string `json:"repo_dir"`
			Path    string `json:"path"`
			Force   bool   `json:"force"`
		}
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return nil, err
		}
		if err := goagent.RemoveWorktree(ctx, p.RepoDir, p.Path, p.Force); err != nil {
			return nil, err
		}
		return map[string]any{"removed": p.Path}, nil

	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}

func dispatchMCP(client *goclient.Client, command any) (any, error) {
	_, op, err := dispatchOperation(cliContext{client: client}, command)
	if err != nil {
		return nil, err
	}
	return op, nil
}

func callMCPServerWeb(client *goclient.Client, rawArgs json.RawMessage) (any, error) {
	var p struct {
		Action        string `json:"action"`
		ID            string `json:"id"`
		ListenAddress string `json:"listen_address"`
		ListenPort    int    `json:"listen_port"`
		TLS           bool   `json:"tls"`
		Cert          string `json:"cert"`
		Key           string `json:"key"`
		Enabled       bool   `json:"enabled"`
		URL           string `json:"url"`
	}
	if err := json.Unmarshal(rawArgs, &p); err != nil {
		return nil, err
	}
	if p.Action == "configure" {
		cfg := goconfig.WebConfig{
			Enabled:       p.Enabled,
			ListenAddress: p.ListenAddress,
			ListenPort:    p.ListenPort,
			TLS:           p.TLS,
			TLSCertFile:   p.Cert,
			TLSKeyFile:    p.Key,
			PublicURL:     p.URL,
		}
		if cfg.PublicURL == "" {
			if cfg.ListenAddress == "" {
				cfg.ListenAddress = "127.0.0.1"
			}
			if cfg.ListenPort == 0 {
				cfg.ListenPort = 8080
			}
		}
		cfg = cfg.Normalized()
		if err := cfg.Validate(); err != nil {
			return nil, err
		}
		var out any
		if err := client.CallTimeout("server.web.configure", cfg, &out, 10*time.Second); err != nil {
			return nil, err
		}
		return out, nil
	}
	method := ""
	params := map[string]any{}
	switch p.Action {
	case "status":
		method = "inspect"
	case "start", "stop":
		method = p.Action
	case "pair":
		method = "pair.create"
	case "devices":
		method = "devices.list"
	case "cancel":
		if _, err := uuid.Parse(p.ID); err != nil {
			return nil, fmt.Errorf("invalid invitation id: %w", err)
		}
		params["id"] = p.ID
		method = "pair.cancel"
	case "revoke":
		if _, err := uuid.Parse(p.ID); err != nil {
			return nil, fmt.Errorf("invalid device id: %w", err)
		}
		params["id"] = p.ID
		method = "devices.revoke"
	default:
		return nil, fmt.Errorf("unknown server web action %q", p.Action)
	}
	var out any
	if err := client.CallTimeout("server.web."+method, params, &out, 10*time.Second); err != nil {
		return nil, err
	}
	return out, nil
}

func callMCPWorkspace(client *goclient.Client, rawArgs json.RawMessage) (any, error) {
	var p struct {
		Action      string `json:"action"`
		WorkspaceID string `json:"workspace_id"`
		Title       string `json:"title"`
		Index       int    `json:"index"`
	}
	if err := json.Unmarshal(rawArgs, &p); err != nil {
		return nil, err
	}
	switch p.Action {
	case "list":
		var state gomodel.StateDump
		if err := client.Call("state.dump", map[string]any{}, &state); err != nil {
			return nil, err
		}
		return state.Workspaces, nil
	case "new":
		return dispatchMCP(client, map[string]any{"type": "workspace.new"})
	case "activate":
		id, err := uuid.Parse(p.WorkspaceID)
		if err != nil {
			return nil, fmt.Errorf("invalid workspace_id: %w", err)
		}
		return dispatchMCP(client, map[string]any{"type": "workspace.activate", "workspace_id": id})
	case "rename":
		if p.Title == "" {
			return nil, errors.New("workspace rename requires title")
		}
		cmd := map[string]any{"type": "workspace.rename", "title": p.Title}
		if p.WorkspaceID != "" {
			id, err := uuid.Parse(p.WorkspaceID)
			if err != nil {
				return nil, fmt.Errorf("invalid workspace_id: %w", err)
			}
			cmd["workspace_id"] = id
		}
		return dispatchMCP(client, cmd)
	case "reorder":
		id, err := uuid.Parse(p.WorkspaceID)
		if err != nil {
			return nil, fmt.Errorf("invalid workspace_id: %w", err)
		}
		return dispatchMCP(client, map[string]any{"type": "workspace.reorder", "workspace_id": id, "index": p.Index})
	case "close":
		cmd := map[string]any{"type": "workspace.delete"}
		if p.WorkspaceID != "" {
			id, err := uuid.Parse(p.WorkspaceID)
			if err != nil {
				return nil, fmt.Errorf("invalid workspace_id: %w", err)
			}
			cmd["workspace_id"] = id
		}
		return dispatchMCP(client, cmd)
	default:
		return nil, fmt.Errorf("unknown workspace action %q", p.Action)
	}
}

func callMCPTab(client *goclient.Client, rawArgs json.RawMessage) (any, error) {
	var p struct {
		Action      string `json:"action"`
		TabID       string `json:"tab_id"`
		WorkspaceID string `json:"workspace_id"`
		Title       string `json:"title"`
		Index       *int   `json:"index"`
	}
	if err := json.Unmarshal(rawArgs, &p); err != nil {
		return nil, err
	}
	switch p.Action {
	case "new":
		cmd := map[string]any{"type": "tab.new"}
		if p.Title != "" {
			cmd["title"] = p.Title
		}
		if p.WorkspaceID != "" {
			id, err := uuid.Parse(p.WorkspaceID)
			if err != nil {
				return nil, fmt.Errorf("invalid workspace_id: %w", err)
			}
			cmd["type"] = "tab.new_in_workspace"
			cmd["workspace_id"] = id
		}
		return dispatchMCP(client, cmd)
	case "activate":
		cmd := map[string]any{"type": "tab.activate"}
		if p.TabID != "" {
			id, err := uuid.Parse(p.TabID)
			if err != nil {
				return nil, fmt.Errorf("invalid tab_id: %w", err)
			}
			cmd["tab_id"] = id
		}
		if p.Index != nil {
			cmd["index"] = *p.Index
		}
		return dispatchMCP(client, cmd)
	case "rename":
		if p.Title == "" {
			return nil, errors.New("tab rename requires title")
		}
		cmd := map[string]any{"type": "tab.rename", "title": p.Title}
		if p.TabID != "" {
			id, err := uuid.Parse(p.TabID)
			if err != nil {
				return nil, fmt.Errorf("invalid tab_id: %w", err)
			}
			cmd["tab_id"] = id
		}
		return dispatchMCP(client, cmd)
	case "move_to_workspace":
		tabID, err := uuid.Parse(p.TabID)
		if err != nil {
			return nil, fmt.Errorf("invalid tab_id: %w", err)
		}
		wsID, err := uuid.Parse(p.WorkspaceID)
		if err != nil {
			return nil, fmt.Errorf("invalid workspace_id: %w", err)
		}
		return dispatchMCP(client, map[string]any{"type": "tab.move_to_workspace", "tab_id": tabID, "workspace_id": wsID})
	case "close":
		cmd := map[string]any{"type": "tab.close"}
		if p.TabID != "" {
			id, err := uuid.Parse(p.TabID)
			if err != nil {
				return nil, fmt.Errorf("invalid tab_id: %w", err)
			}
			cmd["tab_id"] = id
		}
		return dispatchMCP(client, cmd)
	default:
		return nil, fmt.Errorf("unknown tab action %q", p.Action)
	}
}

func callMCPPaneManage(client *goclient.Client, rawArgs json.RawMessage) (any, error) {
	var p struct {
		Action      string `json:"action"`
		PaneID      string `json:"pane_id"`
		WorkspaceID string `json:"workspace_id"`
		Label       string `json:"label"`
	}
	if err := json.Unmarshal(rawArgs, &p); err != nil {
		return nil, err
	}
	switch p.Action {
	case "rename_agent":
		if p.Label == "" {
			return nil, errors.New("rename_agent requires label")
		}
		cmd := map[string]any{"type": "pane.agent_rename", "label": p.Label}
		if p.PaneID != "" {
			id, err := uuid.Parse(p.PaneID)
			if err != nil {
				return nil, fmt.Errorf("invalid pane_id: %w", err)
			}
			cmd["pane_id"] = id
		}
		return dispatchMCP(client, cmd)
	case "move_to_workspace":
		pid, err := uuid.Parse(p.PaneID)
		if err != nil {
			return nil, fmt.Errorf("invalid pane_id: %w", err)
		}
		wid, err := uuid.Parse(p.WorkspaceID)
		if err != nil {
			return nil, fmt.Errorf("invalid workspace_id: %w", err)
		}
		return dispatchMCP(client, map[string]any{"type": "pane.move_to_workspace", "pane_id": pid, "workspace_id": wid})
	case "promote_to_tab":
		cmd := map[string]any{"type": "pane.promote_to_tab"}
		if p.PaneID != "" {
			id, err := uuid.Parse(p.PaneID)
			if err != nil {
				return nil, fmt.Errorf("invalid pane_id: %w", err)
			}
			cmd["pane_id"] = id
		}
		return dispatchMCP(client, cmd)
	case "close":
		cmd := map[string]any{"type": "pane.close"}
		if p.PaneID != "" {
			id, err := uuid.Parse(p.PaneID)
			if err != nil {
				return nil, fmt.Errorf("invalid pane_id: %w", err)
			}
			cmd["pane_id"] = id
		}
		return dispatchMCP(client, cmd)
	default:
		return nil, fmt.Errorf("unknown pane manage action %q", p.Action)
	}
}

func callMCPUI(client *goclient.Client, name string, rawArgs json.RawMessage) (any, error) {
	var p struct {
		WindowID   string  `json:"window_id"`
		PaneID     string  `json:"pane_id"`
		StartRow   *int    `json:"start_row"`
		Rows       *int    `json:"rows"`
		Keystroke  string  `json:"keystroke"`
		X          float32 `json:"x"`
		Y          float32 `json:"y"`
		ToX        float32 `json:"to_x"`
		ToY        float32 `json:"to_y"`
		DX         float32 `json:"dx"`
		DY         float32 `json:"dy"`
		ClickCount int     `json:"click_count"`
		Shift      bool    `json:"shift"`
		Action     string  `json:"action"`
		Output     string  `json:"output"`
	}
	if err := json.Unmarshal(rawArgs, &p); err != nil {
		return nil, err
	}
	params := map[string]any{}
	if p.WindowID != "" {
		id, err := uuid.Parse(p.WindowID)
		if err != nil {
			return nil, fmt.Errorf("invalid window_id: %w", err)
		}
		params["window_id"] = id
	}
	method := ""
	switch name {
	case "water_ui_state":
		method = "ui.snapshot"
	case "water_ui_content":
		id, err := uuid.Parse(p.PaneID)
		if err != nil {
			return nil, fmt.Errorf("invalid pane_id: %w", err)
		}
		params["pane_id"] = id
		if p.StartRow != nil {
			params["start_row"] = *p.StartRow
		}
		if p.Rows != nil {
			params["rows"] = *p.Rows
		}
		method = "ui.content"
	case "water_ui_key":
		if p.Keystroke == "" {
			return nil, errors.New("water_ui_key requires keystroke")
		}
		params["keystroke"] = p.Keystroke
		method = "ui.keystroke"
	case "water_ui_click":
		cc := p.ClickCount
		if cc <= 0 {
			cc = 1
		}
		params["x"] = p.X
		params["y"] = p.Y
		params["click_count"] = cc
		params["shift"] = p.Shift
		method = "ui.click"
	case "water_ui_drag":
		params["x"] = p.X
		params["y"] = p.Y
		params["to_x"] = p.ToX
		params["to_y"] = p.ToY
		method = "ui.drag"
	case "water_ui_wheel":
		params["x"] = p.X
		params["y"] = p.Y
		params["dx"] = p.DX
		params["dy"] = p.DY
		method = "ui.wheel"
	case "water_ui_menu":
		if p.Action == "" {
			return nil, errors.New("water_ui_menu requires action")
		}
		params["action"] = p.Action
		method = "ui.menu"
	case "water_ui_screenshot":
		outPath := p.Output
		if outPath == "" {
			outPath = "target/water-screenshot.png"
		}
		params["path"] = outPath
		method = "ui.screenshot"
	}
	var out any
	if err := client.Call(method, params, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func callMCPAgentProfiles(client *goclient.Client, rawArgs json.RawMessage) (any, error) {
	var p struct {
		Action     string `json:"action"`
		PaneID     string `json:"pane_id"`
		TerminalID string `json:"terminal_id"`
		File       string `json:"file"`
	}
	if err := json.Unmarshal(rawArgs, &p); err != nil {
		return nil, err
	}
	command := map[string]any{}
	if p.PaneID != "" {
		id, err := uuid.Parse(p.PaneID)
		if err != nil {
			return nil, fmt.Errorf("invalid pane_id: %w", err)
		}
		command["pane_id"] = id
	}
	if p.TerminalID != "" {
		id, err := uuid.Parse(p.TerminalID)
		if err != nil {
			return nil, fmt.Errorf("invalid terminal_id: %w", err)
		}
		command["terminal_id"] = id
	}
	switch p.Action {
	case "list", "export":
		command["type"] = "agents.inspect"
	case "configure", "test":
		if p.Action == "configure" {
			command["type"] = "agents.configure"
			if p.File == "" {
				return nil, errors.New("configure requires file path")
			}
		} else {
			command["type"] = "agents.test"
		}
		if p.File != "" {
			data, err := os.ReadFile(p.File)
			if err != nil {
				return nil, err
			}
			cfg, err := goagent.ParseConfig(data)
			if err != nil {
				return nil, err
			}
			command["config"] = cfg
		}
	default:
		return nil, fmt.Errorf("unknown agent profile action %q", p.Action)
	}
	var out any
	if err := client.Dispatch(command, &out); err != nil {
		return nil, err
	}
	if p.Action == "export" {
		if m, ok := out.(map[string]any); ok {
			return m["config"], nil
		}
	}
	return out, nil
}

func readMCPPaneContent(client *goclient.Client, paneID uuid.UUID, row, rows, col, cols int) (map[string]any, error) {
	var state gomodel.StateDump
	if err := client.Call("state.dump", map[string]any{}, &state); err != nil {
		return nil, err
	}
	termID, ok := terminalForPaneState(state, paneID)
	if !ok {
		return nil, errors.New("the requested pane does not contain a terminal")
	}
	var replay terminalReplay
	if err := client.Call("terminal.snapshot", map[string]any{"terminal_id": termID}, &replay); err != nil {
		return nil, err
	}
	emu := govt.New(replay.Size.Columns, replay.Size.Lines, 10000)
	defer emu.Close()
	for _, ev := range replay.Events {
		applyCLIWireEvent(emu, ev)
	}
	snap := emu.Snapshot()
	if row < 0 {
		row = 0
	}
	if col < 0 {
		col = 0
	}
	if rows <= 0 {
		rows = snap.Rows - row
	}
	if cols <= 0 {
		cols = snap.Cols - col
	}
	rowEnd := minInt(snap.Rows, row+maxInt(rows, 0))
	colEnd := minInt(snap.Cols, col+maxInt(cols, 0))
	lines := make([]string, 0, maxInt(rowEnd-row, 0))
	for y := row; y < rowEnd; y++ {
		var b strings.Builder
		for x := col; x < colEnd; x++ {
			cell := snap.RowsData[y].Cells[x]
			if cell.Width == 0 {
				continue
			}
			if cell.Text == "" {
				b.WriteByte(' ')
			} else {
				b.WriteString(cell.Text)
			}
		}
		lines = append(lines, strings.TrimRight(b.String(), " "))
	}
	return map[string]any{
		"pane_id": paneID, "terminal_id": termID,
		"row": row, "column": col, "rows": rowEnd - row, "columns": colEnd - col,
		"text": strings.Join(lines, "\n"), "lines": lines,
	}, nil
}
