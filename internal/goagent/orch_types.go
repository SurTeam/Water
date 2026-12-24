package goagent

import (
	"context"
	"fmt"
	"strings"
	"time"

)

// AgentKind identifies an orchestrated coding agent backed by a native daemon/RPC protocol.
type AgentKind string

const (
	AgentClaude AgentKind = "claude"
	AgentCodex  AgentKind = "codex"
	AgentPi     AgentKind = "pi"
)

// NormalizeAgentKind canonicalizes aliases such as "claude_code" or "claude-code".
func NormalizeAgentKind(raw string) (AgentKind, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "claude", "claude_code", "claude-code":
		return AgentClaude, nil
	case "codex", "openai-codex":
		return AgentCodex, nil
	case "pi", "pi-coding-agent", "pi_coding_agent":
		return AgentPi, nil
	default:
		return "", fmt.Errorf("unsupported orchestrated agent %q (supported: claude, codex, pi)", raw)
	}
}

// ApprovalPolicy controls how a daemon session handles server-initiated
// permission/approval or extension UI requests when running headlessly.
type ApprovalPolicy string

const (
	ApprovalAutoApprove ApprovalPolicy = "auto_approve"
	ApprovalDeny        ApprovalPolicy = "deny"
)

// SessionState describes the lifecycle state of an orchestrated agent session.
type SessionState string

const (
	StateStarting SessionState = "starting"
	StateIdle     SessionState = "idle"
	StateRunning  SessionState = "running"
	StateError    SessionState = "error"
	StateStopped  SessionState = "stopped"
)

// Event is a normalized structured event emitted by any native agent daemon.
type Event struct {
	Seq       uint64         `json:"seq"`
	Timestamp time.Time      `json:"timestamp"`
	Type      string         `json:"type"` // init, text_delta, assistant, tool_use, status, approval, turn_completed, error
	Text      string         `json:"text,omitempty"`
	Detail    map[string]any `json:"detail,omitempty"`
}

// TurnResult captures the outcome of a single orchestrated prompt/turn.
type TurnResult struct {
	TurnIndex int            `json:"turn_index"`
	Prompt    string         `json:"prompt"`
	Text      string         `json:"text"`
	SessionID string         `json:"session_id,omitempty"`
	TurnID    string         `json:"turn_id,omitempty"`
	IsError   bool           `json:"is_error,omitempty"`
	Error     string         `json:"error,omitempty"`
	CostUSD   float64        `json:"cost_usd,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
	StartedAt time.Time      `json:"started_at"`
	EndedAt   time.Time      `json:"ended_at"`
}

// SessionOptions configures launching a native agent daemon subprocess.
type SessionOptions struct {
	Kind           AgentKind
	Binary         string
	ExtraArgs      []string
	CWD            string
	Env            []string
	Model          string
	Provider       string // Used by Pi (--provider)
	Sandbox        string // Used by Codex (read-only, workspace-write, danger-full-access)
	PermissionMode string // Used by Claude (--permission-mode)
	MCPConfig      string // Optional MCP config path/JSON for Claude
	NoSession      bool   // Disable persistent session files where supported
	ApprovalPolicy ApprovalPolicy
	OnEvent        func(Event)
}

// Session is a long-lived native daemon/RPC connection to a coding agent subprocess.
type Session interface {
	Kind() AgentKind
	SessionID() string
	SendTurn(ctx context.Context, prompt string) (TurnResult, error)
	Interrupt(ctx context.Context) error
	Close() error
}

// Driver starts a native daemon session for a specific agent kind.
type Driver interface {
	Kind() AgentKind
	Start(ctx context.Context, opts SessionOptions) (Session, error)
}
