package goagent

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	maxRetainedEvents = 256
	maxRetainedTurns  = 64
)

// SpawnRequest starts a new orchestrated agent session.
type SpawnRequest struct {
	Agent          string         `json:"agent"`
	Binary         string         `json:"binary,omitempty"`
	ExtraArgs      []string       `json:"extra_args,omitempty"`
	CWD            string         `json:"cwd,omitempty"`
	Model          string         `json:"model,omitempty"`
	Provider       string         `json:"provider,omitempty"`
	Sandbox        string         `json:"sandbox,omitempty"`
	PermissionMode string         `json:"permission_mode,omitempty"`
	MCPConfig      string         `json:"mcp_config,omitempty"`
	NoSession      bool           `json:"no_session,omitempty"`
	ApprovalPolicy ApprovalPolicy `json:"approval_policy,omitempty"`

	// Optional Git worktree isolation.
	Worktree       bool   `json:"worktree,omitempty"`
	WorktreeBranch string `json:"worktree_branch,omitempty"`
	WorktreePath   string `json:"worktree_path,omitempty"`
	WorktreeBase   string `json:"worktree_base,omitempty"`

	// Optional initial prompt to execute immediately after startup.
	Prompt    string `json:"prompt,omitempty"`
	Wait      bool   `json:"wait,omitempty"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

// RunSnapshot is the serialized view of an orchestrated agent session.
type RunSnapshot struct {
	ID            string       `json:"id"`
	Agent         AgentKind    `json:"agent"`
	State         SessionState `json:"state"`
	SessionID     string       `json:"session_id,omitempty"`
	CWD           string       `json:"cwd,omitempty"`
	Worktree      *Worktree    `json:"worktree,omitempty"`
	TurnCount     int          `json:"turn_count"`
	LastOutput    string       `json:"last_output,omitempty"`
	LastError     string       `json:"last_error,omitempty"`
	Turns         []TurnResult `json:"turns,omitempty"`
	RecentEvents  []Event      `json:"recent_events,omitempty"`
	CreatedAt     time.Time    `json:"created_at"`
	UpdatedAt     time.Time    `json:"updated_at"`
}

type managedRun struct {
	id         string
	agent      AgentKind
	cwd        string
	repoRoot   string
	worktree   *Worktree
	session    Session
	createdAt  time.Time

	mu          sync.Mutex
	state       SessionState
	lastOutput  string
	lastError   string
	turns       []TurnResult
	events      []Event
	updatedAt   time.Time
	turnDone    chan struct{}
	cancelTurn  context.CancelFunc
}

func (r *managedRun) recordEvent(ev Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.events) >= maxRetainedEvents {
		copy(r.events, r.events[1:])
		r.events[len(r.events)-1] = ev
	} else {
		r.events = append(r.events, ev)
	}
	r.updatedAt = time.Now().UTC()
}

func (r *managedRun) snapshot(includeTurns bool, tailEvents int) RunSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	snap := RunSnapshot{
		ID:         r.id,
		Agent:      r.agent,
		State:      r.state,
		SessionID:  r.session.SessionID(),
		CWD:        r.cwd,
		Worktree:   r.worktree,
		TurnCount:  len(r.turns),
		LastOutput: r.lastOutput,
		LastError:  r.lastError,
		CreatedAt:  r.createdAt,
		UpdatedAt:  r.updatedAt,
	}
	if includeTurns && len(r.turns) > 0 {
		snap.Turns = append([]TurnResult(nil), r.turns...)
	}
	if tailEvents > 0 && len(r.events) > 0 {
		start := len(r.events) - tailEvents
		if start < 0 {
			start = 0
		}
		snap.RecentEvents = append([]Event(nil), r.events[start:]...)
	}
	return snap
}

// Manager coordinates concurrent orchestrated agent sessions.
type Manager struct {
	mu      sync.RWMutex
	drivers map[AgentKind]Driver
	runs    map[string]*managedRun
}

// NewManager creates an orchestration manager with built-in native daemon
// drivers for Claude Code, Codex, and Pi.
func NewManager() *Manager {
	m := &Manager{
		drivers: make(map[AgentKind]Driver),
		runs:    make(map[string]*managedRun),
	}
	m.RegisterDriver(ClaudeDriver{})
	m.RegisterDriver(CodexDriver{})
	m.RegisterDriver(PiDriver{})
	return m
}

// RegisterDriver registers or overrides the driver for an AgentKind.
func (m *Manager) RegisterDriver(d Driver) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.drivers[d.Kind()] = d
}

// Spawn starts a new native daemon agent session and optionally runs an initial prompt.
func (m *Manager) Spawn(ctx context.Context, req SpawnRequest) (RunSnapshot, error) {
	kind, err := NormalizeAgentKind(req.Agent)
	if err != nil {
		return RunSnapshot{}, err
	}
	m.mu.RLock()
	driver, ok := m.drivers[kind]
	m.mu.RUnlock()
	if !ok {
		return RunSnapshot{}, fmt.Errorf("no driver registered for %s", kind)
	}

	id := uuid.NewString()
	cwd := strings.TrimSpace(req.CWD)
	var wt *Worktree
	var repoRoot string

	if req.Worktree {
		root, err := RepoRoot(ctx, cwd)
		if err != nil {
			return RunSnapshot{}, fmt.Errorf("worktree requested: %w", err)
		}
		repoRoot = root
		branch := strings.TrimSpace(req.WorktreeBranch)
		if branch == "" {
			branch = fmt.Sprintf("water/%s-%s", kind, id[:8])
		}
		created, err := CreateWorktree(ctx, CreateWorktreeOptions{
			RepoDir: root,
			Path:    req.WorktreePath,
			Branch:  branch,
			BaseRef: req.WorktreeBase,
		})
		if err != nil {
			return RunSnapshot{}, err
		}
		wt = &created
		cwd = created.Path
	}

	now := time.Now().UTC()
	run := &managedRun{
		id:        id,
		agent:     kind,
		cwd:       cwd,
		repoRoot:  repoRoot,
		worktree:  wt,
		createdAt: now,
		updatedAt: now,
		state:     StateStarting,
	}

	sess, err := driver.Start(ctx, SessionOptions{
		Kind:           kind,
		Binary:         req.Binary,
		ExtraArgs:      req.ExtraArgs,
		CWD:            cwd,
		Model:          req.Model,
		Provider:       req.Provider,
		Sandbox:        req.Sandbox,
		PermissionMode: req.PermissionMode,
		MCPConfig:      req.MCPConfig,
		NoSession:      req.NoSession,
		ApprovalPolicy: req.ApprovalPolicy,
		OnEvent:        run.recordEvent,
	})
	if err != nil {
		if wt != nil && repoRoot != "" {
			_ = RemoveWorktree(context.Background(), repoRoot, wt.Path, true)
		}
		return RunSnapshot{}, err
	}
	run.session = sess
	run.state = StateIdle

	m.mu.Lock()
	m.runs[id] = run
	m.mu.Unlock()

	if strings.TrimSpace(req.Prompt) != "" {
		timeout := time.Duration(req.TimeoutMS) * time.Millisecond
		if err := m.startTurn(run, req.Prompt, timeout); err != nil {
			return run.snapshot(true, 16), err
		}
		if req.Wait {
			return m.Wait(ctx, id, timeout)
		}
	}
	return run.snapshot(true, 16), nil
}

// Send submits a follow-up prompt/turn to an existing idle orchestrated agent session.
func (m *Manager) Send(ctx context.Context, id, prompt string, wait bool, timeout time.Duration) (RunSnapshot, error) {
	if strings.TrimSpace(prompt) == "" {
		return RunSnapshot{}, errors.New("prompt is required")
	}
	run, err := m.getRun(id)
	if err != nil {
		return RunSnapshot{}, err
	}
	if err := m.startTurn(run, prompt, timeout); err != nil {
		return run.snapshot(true, 16), err
	}
	if wait {
		return m.Wait(ctx, id, timeout)
	}
	return run.snapshot(true, 16), nil
}

func (m *Manager) startTurn(run *managedRun, prompt string, timeout time.Duration) error {
	run.mu.Lock()
	if run.state == StateStopped {
		run.mu.Unlock()
		return errors.New("agent session is stopped")
	}
	if run.state == StateRunning {
		run.mu.Unlock()
		return errors.New("agent session already has an active turn")
	}
	turnCtx := context.Background()
	var cancel context.CancelFunc
	if timeout > 0 {
		turnCtx, cancel = context.WithTimeout(turnCtx, timeout)
	} else {
		turnCtx, cancel = context.WithCancel(turnCtx)
	}
	done := make(chan struct{})
	run.state = StateRunning
	run.lastError = ""
	run.turnDone = done
	run.cancelTurn = cancel
	run.updatedAt = time.Now().UTC()
	run.mu.Unlock()

	go func() {
		defer close(done)
		defer cancel()
		res, err := run.session.SendTurn(turnCtx, prompt)
		run.mu.Lock()
		defer run.mu.Unlock()
		if len(run.turns) >= maxRetainedTurns {
			copy(run.turns, run.turns[1:])
			run.turns[len(run.turns)-1] = res
		} else {
			run.turns = append(run.turns, res)
		}
		if res.Text != "" {
			run.lastOutput = res.Text
		}
		if err != nil {
			run.lastError = err.Error()
			if run.state != StateStopped {
				run.state = StateError
			}
		} else if run.state != StateStopped {
			run.state = StateIdle
		}
		run.cancelTurn = nil
		run.updatedAt = time.Now().UTC()
	}()
	return nil
}

// Wait blocks until the active turn on session id finishes or timeout/ctx expires.
func (m *Manager) Wait(ctx context.Context, id string, timeout time.Duration) (RunSnapshot, error) {
	run, err := m.getRun(id)
	if err != nil {
		return RunSnapshot{}, err
	}
	run.mu.Lock()
	done := run.turnDone
	run.mu.Unlock()
	if done == nil {
		return run.snapshot(true, 32), nil
	}
	waitCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	select {
	case <-done:
		return run.snapshot(true, 32), nil
	case <-waitCtx.Done():
		return run.snapshot(true, 32), waitCtx.Err()
	}
}

// Read returns the current snapshot, turn history, and tail events for session id.
func (m *Manager) Read(id string, tailEvents int) (RunSnapshot, error) {
	run, err := m.getRun(id)
	if err != nil {
		return RunSnapshot{}, err
	}
	if tailEvents <= 0 {
		tailEvents = 32
	}
	if tailEvents > maxRetainedEvents {
		tailEvents = maxRetainedEvents
	}
	return run.snapshot(true, tailEvents), nil
}

// List returns snapshots of all orchestrated sessions sorted by creation time.
func (m *Manager) List() []RunSnapshot {
	m.mu.RLock()
	runs := make([]*managedRun, 0, len(m.runs))
	for _, r := range m.runs {
		runs = append(runs, r)
	}
	m.mu.RUnlock()

	out := make([]RunSnapshot, 0, len(runs))
	for _, r := range runs {
		out = append(out, r.snapshot(false, 0))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// Interrupt aborts an in-flight turn on session id using its native daemon protocol.
func (m *Manager) Interrupt(ctx context.Context, id string) error {
	run, err := m.getRun(id)
	if err != nil {
		return err
	}
	return run.session.Interrupt(ctx)
}

// Stop shuts down session id cleanly and optionally removes its created Git worktree.
func (m *Manager) Stop(ctx context.Context, id string, removeWorktree bool) (RunSnapshot, error) {
	run, err := m.getRun(id)
	if err != nil {
		return RunSnapshot{}, err
	}
	run.mu.Lock()
	cancel := run.cancelTurn
	run.state = StateStopped
	run.updatedAt = time.Now().UTC()
	run.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	_ = run.session.Close()

	if removeWorktree && run.worktree != nil && run.repoRoot != "" {
		if rmErr := RemoveWorktree(ctx, run.repoRoot, run.worktree.Path, true); rmErr != nil {
			return run.snapshot(true, 16), rmErr
		}
	}
	return run.snapshot(true, 16), nil
}

// Close shuts down all managed agent sessions.
func (m *Manager) Close() {
	m.mu.RLock()
	runs := make([]*managedRun, 0, len(m.runs))
	for _, r := range m.runs {
		runs = append(runs, r)
	}
	m.mu.RUnlock()
	for _, r := range runs {
		r.mu.Lock()
		cancel := r.cancelTurn
		r.state = StateStopped
		r.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		_ = r.session.Close()
	}
}

func (m *Manager) getRun(id string) (*managedRun, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.runs[strings.TrimSpace(id)]
	if !ok {
		return nil, fmt.Errorf("orchestrated agent session %q not found", id)
	}
	return r, nil
}
