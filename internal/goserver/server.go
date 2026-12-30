package goserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SurTeam/Water/internal/goagent"
	"github.com/SurTeam/Water/internal/gobuild"
	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/gometrics"
	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/SurTeam/Water/internal/goplatform"
	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/SurTeam/Water/internal/gosupervisor"
	"github.com/SurTeam/Water/internal/goterminal"
	"github.com/google/uuid"
)

type Server struct {
	SocketPath              string
	Build                   string
	Version                 string
	Revision                string
	InstanceID              uuid.UUID
	commandMu               sync.Mutex
	recovery                atomic.Pointer[recoveryLease]
	lastRecovery            uuid.UUID
	Config                  goconfig.AppConfig
	agentRevision           uint64
	agentConfig             goagent.Config
	agentRegistry           *goagent.Registry
	sampleForeground        func(context.Context) (map[uuid.UUID]goagent.Process, error)
	sampleForegroundProcess func(context.Context, uuid.UUID) (goagent.Process, error)
	ConfigPath              string
	web                     *webService
	webActive               atomic.Bool

	registry                *goterminal.Registry
	supervisorBaseSocket    string
	supervisorSocket        string
	legacySupervisorSockets []string
	preserveSupervisor      atomic.Bool
	lifecycleMu             sync.Mutex
	sharedSupervisor        bool
	model                   *gomodel.Model
	listener                net.Listener
	closing                 chan struct{}
	once                    sync.Once

	opsMu   sync.RWMutex
	ops     map[uuid.UUID]OperationSnapshot
	opOrder []uuid.UUID

	sessionsMu      sync.RWMutex
	sessions        map[*session]struct{}
	focusedSession  *session
	guiDraining     bool
	sessionsChanged chan struct{}

	uiSeq       atomic.Uint64
	pendingUIMu sync.Mutex
	pendingUI   map[uint64]chan goprotocol.WireMessage

	eventsMu sync.RWMutex
	events   []appEvent
	eventSeq atomic.Uint64
}

type OperationSnapshot struct {
	ID      uuid.UUID            `json:"id"`
	Command json.RawMessage      `json:"command"`
	Status  string               `json:"status"`
	Result  any                  `json:"result,omitempty"`
	Error   *goprotocol.RPCError `json:"error,omitempty"`
}

type terminalAttachResponse struct {
	TerminalID uuid.UUID                      `json:"terminal_id"`
	FirstSeq   *uint64                        `json:"first_seq"`
	LastSeq    uint64                         `json:"last_seq"`
	Size       goprotocol.TerminalSize        `json:"size"`
	Replay     []goprotocol.WireTerminalEvent `json:"replay"`
}

func New(socketPath string) *Server {
	return NewWithConfig(socketPath, goconfig.Default())
}

func NewWithConfig(socketPath string, config goconfig.AppConfig) *Server {
	config = config.Normalized()
	srv := &Server{
		SocketPath:      socketPath,
		Build:           gobuild.Variant,
		Version:         gobuild.Version,
		Revision:        gobuild.ServerRevision,
		InstanceID:      uuid.New(),
		Config:          config,
		registry:        goterminal.NewRegistryWithScrollback(config.Terminal.ScrollbackLines),
		model:           gomodel.New(),
		closing:         make(chan struct{}),
		ops:             make(map[uuid.UUID]OperationSnapshot),
		sessions:        make(map[*session]struct{}),
		sessionsChanged: make(chan struct{}, 1),
		pendingUI:       make(map[uint64]chan goprotocol.WireMessage),
	}
	srv.sampleForeground = srv.registry.SampleForegroundProcesses
	srv.sampleForegroundProcess = srv.registry.ForegroundProcess
	srv.agentRevision = 1
	srv.agentConfig = goagent.Clone(config.Agents)
	srv.agentRegistry, _ = goagent.Compile(srv.agentConfig)
	if srv.agentRegistry == nil {
		srv.agentRegistry, _ = goagent.Compile(goagent.Config{})
	}
	srv.web = newWebService(srv, config.Web)
	return srv
}

func (s *Server) Initialize(initialWorkspace, initialTerminal bool) error {
	if !initialWorkspace {
		return nil
	}
	if len(s.model.Dump().Workspaces) != 0 {
		return nil
	}
	if initialTerminal {
		_, rpcErr := s.executeCommand("workspace.new", json.RawMessage(`{"type":"workspace.new"}`))
		if rpcErr != nil {
			return rpcErr
		}
		return nil
	}
	s.model.CreateWorkspace("")
	return nil
}

func (s *Server) ListenAndServe() error {
	return s.ListenAndServeWithStartup(nil)
}

// ListenAndServeWithStartup claims the endpoint before starting a supervisor or
// initializing terminals. A competing process must not create backend state.
func (s *Server) ListenAndServeWithStartup(startup func() error) error {
	if s.SocketPath == "" {
		return errors.New("socket path is required")
	}
	if err := os.MkdirAll(filepath.Dir(s.SocketPath), 0o755); err != nil {
		return err
	}
	ln, cleanup, err := listenOwnedSocket(s.SocketPath)
	if err != nil {
		return err
	}
	s.listener = ln
	defer cleanup()
	if startup != nil {
		if err := startup(); err != nil {
			return err
		}
	}
	if s.Config.Web.Enabled {
		if err := s.web.start(); err != nil {
			return err
		}
	}
	defer s.web.stop()
	go s.monitorForegroundProcesses()

	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-s.closing:
				return nil
			default:
				return err
			}
		}
		go s.handleConn(conn)
	}
}

func (s *Server) shutdownSupervisor(socket string) error {
	client, err := gosupervisor.Dial(socket)
	if err != nil {
		if goplatform.ConnectionRefused(err) {
			goplatform.RemoveStaleOwnedSocket(socket)
			return nil
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer client.Close()
	// A shared supervisor may still hold another server's panes. Generation
	// sockets started for new shells belong only to this server.
	shared := s.sharedSupervisor && socket == s.supervisorBaseSocket
	if shared {
		s.registry.CloseAll()
		terms, listErr := client.List()
		if listErr != nil {
			return listErr
		}
		if !hasLiveTerminals(terms) {
			if err := client.Shutdown(); err != nil {
				return err
			}
		}
		return nil
	}
	if err := client.Shutdown(); err != nil {
		return err
	}
	return nil
}

func (s *Server) Close() error {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	var err error
	s.once.Do(func() {
		close(s.closing)
		s.web.stop()
		if s.supervisorSocket != "" {
			// Only a validated recovery shutdown leaves programs for a successor.
			if !s.preserveSupervisor.Load() {
				err = s.shutdownSupervisor(s.supervisorSocket)
				for _, legacy := range s.legacySupervisorSockets {
					err = errors.Join(err, s.shutdownSupervisor(legacy))
				}
			}
			s.detachSupervisor()
		} else {
			s.registry.CloseAll()
		}
		if s.listener != nil {
			err = errors.Join(err, s.listener.Close())
		}
		s.sessionsMu.RLock()
		for ss := range s.sessions {
			_ = ss.conn.Close()
		}
		s.sessionsMu.RUnlock()
	})
	return err
}

type session struct {
	conn             net.Conn
	mu               sync.Mutex
	attachments      map[uuid.UUID]func()
	compactSnapshots bool
	id               uuid.UUID
	diagnostic       bool
	opened           bool
	browser          bool
	tui              bool
	terminalOnly     bool

	snapshotRequests chan struct{}
	done             chan struct{}
	closeOnce        sync.Once
}

func (ss *session) write(v any) error {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.writeFrame(func() error { return goprotocol.WriteJSON(ss.conn, v) })
}

func (ss *session) writeTerminal(id uuid.UUID, ev goprotocol.TerminalEvent) error {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.writeFrame(func() error { return goprotocol.WriteTerminal(ss.conn, id, ev) })
}

// Called with the session writer lock held. A stalled reader must eventually
// release both the writer and any request waiting behind it. After a partial
// frame fails the connection cannot be reused safely.
func (ss *session) writeFrame(write func() error) error {
	if err := ss.conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		_ = ss.conn.Close()
		return err
	}
	err := write()
	if err != nil {
		_ = ss.conn.Close()
	}
	return err
}

func (ss *session) close() {
	ss.closeOnce.Do(func() {
		close(ss.done)
		for _, cancel := range ss.attachments {
			cancel()
		}
		_ = ss.conn.Close()
	})
}

func (ss *session) requestSnapshot() {
	select {
	case ss.snapshotRequests <- struct{}{}:
	default:
		// Latest-wins: a pending notification will serialize the newest model
		// revision once the session writer becomes available.
	}
}

func (s *Server) handleConn(conn net.Conn) {
	ss := &session{
		conn:             conn,
		id:               uuid.New(),
		attachments:      make(map[uuid.UUID]func()),
		snapshotRequests: make(chan struct{}, 1),
		done:             make(chan struct{}),
	}
	_, ss.browser = conn.(*webConnection)
	go s.snapshotLoop(ss)
	defer func() {
		s.dropSession(ss)
		ss.close()
	}()

	for {
		frame, err := goprotocol.ReadFrame(conn)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				// Session failures must not take down the server.
			}
			return
		}
		if frame.Input != nil {
			if err := s.handleBinaryInput(ss, frame.Input); err != nil {
				_ = ss.write(goprotocol.Failure(0, "INVALID_FRAME", err.Error()))
			}
			continue
		}
		if frame.Terminal != nil {
			_ = ss.write(goprotocol.Failure(0, "INVALID_FRAME", "client terminal frames are not accepted"))
			continue
		}
		var msg goprotocol.WireMessage
		if err := json.Unmarshal(frame.JSON, &msg); err != nil {
			_ = ss.write(goprotocol.Failure(0, "INVALID_JSON", err.Error()))
			continue
		}
		metadata := msg.Method == "server.inspect" || msg.Method == "session.open" || msg.Method == "recovery.prepare" || msg.Method == "recovery.cancel" || msg.Method == "recovery.shutdown" || strings.HasPrefix(msg.Method, "ui.") && ss.diagnostic
		if msg.OK == nil && (msg.BuildVariant != s.Build || msg.ProtocolVersion != goprotocol.ProtocolVersion && !metadata) {
			_ = ss.write(goprotocol.Failure(
				msg.RequestID,
				"INCOMPATIBLE_SERVER",
				"protocol version and dev/release variant must match",
			))
			continue
		}
		if ss.browser {
			if !ss.opened && msg.Method != "session.open" && msg.Method != "ping" && msg.Method != "server.inspect" && msg.Method != "server.info" {
				_ = ss.write(goprotocol.Failure(msg.RequestID, "FORBIDDEN", "open an authenticated browser session first"))
				continue
			}
			if err := validateWebRequest(msg); err != nil {
				_ = ss.write(goprotocol.Failure(msg.RequestID, "FORBIDDEN", err.Error()))
				continue
			}
		}
		if msg.OK != nil {
			s.deliverUIReply(msg)
			continue
		}
		if err := s.dispatch(ss, msg); err != nil {
			_ = ss.write(goprotocol.Failure(msg.RequestID, "REQUEST_FAILED", err.Error()))
		}
	}
}

// handleBinaryInput applies one WT5 frame without involving the command lock
// or operation history. Input is accepted only after the session has opened,
// and browser sessions still pass the same authorization gate as commands.
func (s *Server) handleBinaryInput(ss *session, frame *goprotocol.TerminalInputFrame) error {
	if !ss.opened {
		return errors.New("open the session before sending terminal input")
	}
	if ss.diagnostic {
		return errors.New("diagnostic session cannot send terminal input")
	}
	// Browser sessions are authenticated before opened. WT5 input is the binary
	// equivalent of the already permitted terminal.send_bytes command.
	if s.recoveryActive() {
		return errors.New("server recovery is in progress")
	}
	if frame.TerminalID == uuid.Nil {
		return errors.New("terminal input requires a terminal id")
	}
	t, ok := s.registry.Get(frame.TerminalID)
	if !ok {
		return errors.New("terminal not found")
	}
	if len(frame.Data) == 0 {
		return nil
	}
	return t.EnqueueInput(frame.Data)
}

func (s *Server) dispatch(ss *session, msg goprotocol.WireMessage) error {
	if ss.diagnostic && msg.Method != "session.open" && msg.Method != "session.release" && msg.Method != "server.inspect" && msg.Method != "server.info" && !strings.HasPrefix(msg.Method, "recovery.") && !strings.HasPrefix(msg.Method, "ui.") {
		return errors.New("server is incompatible; use Server settings to inspect or restart with recovery")
	}
	if strings.HasPrefix(msg.Method, "server.web.") {
		return s.webRequest(ss, msg)
	}
	switch msg.Method {
	case "ping":
		return ss.write(goprotocol.Success(msg.RequestID, map[string]any{
			"protocol_version": goprotocol.ProtocolVersion,
		}))
	case "server.inspect", "server.info":
		return ss.write(goprotocol.Success(msg.RequestID, s.serverInfo()))
	case "recovery.prepare", "recovery.cancel", "recovery.shutdown":
		return s.recoveryRequest(ss, msg)
	case "session.open":
		if ss.opened {
			return errors.New("session is already open")
		}
		var p struct {
			Role             string                 `json:"role"`
			CompactSnapshots bool                   `json:"compact_snapshots"`
			Client           *goprotocol.Descriptor `json:"client"`
		}
		if len(msg.Params) > 0 {
			if err := json.Unmarshal(msg.Params, &p); err != nil {
				return err
			}
		}
		ss.tui = p.Role == "tui"
		ss.terminalOnly = p.Role == "terminal" && !ss.browser
		isGUI := p.Role == "gui" || ss.tui || ss.browser
		var compatibility goprotocol.Compatibility
		if p.Client != nil {
			compatibility = goprotocol.Assess(*p.Client, s.descriptor())
			ss.diagnostic = !compatibility.Compatible
		} else if msg.ProtocolVersion != goprotocol.ProtocolVersion {
			return errors.New("diagnostic session requires a GUI descriptor")
		}
		s.commandMu.Lock()
		busy := s.recoveryActiveLocked()
		if busy {
			s.commandMu.Unlock()
			return errors.New("server recovery is in progress")
		}
		if isGUI {
			ss.compactSnapshots = p.CompactSnapshots
			// Register before acknowledging session.open. Once OpenSession
			// returns, callers must be able to route UI automation immediately.
			if !s.addSession(ss) {
				s.commandMu.Unlock()
				return errors.New("server is shutting down after the last window closed")
			}
		}
		ss.opened = true
		// Admission is atomic with recovery, but network I/O must not hold
		// the global command lock: one stalled GUI cannot freeze the server.
		s.commandMu.Unlock()
		if ss.browser {
			_ = ss.conn.SetReadDeadline(time.Time{})
		}
		if err := ss.write(goprotocol.Success(msg.RequestID, map[string]any{
			"window_id":        ss.id,
			"server_pid":       os.Getpid(),
			"protocol_version": goprotocol.ProtocolVersion,
			"server_version":   s.Version,
			"api_signature":    goprotocol.APISignature,
			"socket_path":      s.SocketPath,
			"server":           s.serverInfo(),
			"compatibility":    compatibility,
			"diagnostic":       ss.diagnostic,
		})); err != nil {
			if isGUI {
				s.dropSession(ss)
			}
			return err
		}
		if isGUI && !ss.diagnostic {
			return s.pushSnapshot(ss)
		}
		return nil
	case "session.focus":
		var p struct {
			Focused bool `json:"focused"`
		}
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return err
		}
		s.sessionsMu.Lock()
		if _, ok := s.sessions[ss]; ok {
			if p.Focused {
				s.focusedSession = ss
			} else if s.focusedSession == ss {
				s.focusedSession = nil
			}
		}
		s.sessionsMu.Unlock()
		return ss.write(goprotocol.Success(msg.RequestID, map[string]any{}))
	case "session.release":
		var p struct {
			ShutdownIfLast bool `json:"shutdown_if_last"`
		}
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return err
		}
		shutdown := s.releaseSession(ss, p.ShutdownIfLast && !ss.browser)
		if ss.browser {
			defer ss.conn.Close()
		}
		if shutdown {
			defer func() { go s.Close() }()
		}
		if err := ss.write(goprotocol.Success(msg.RequestID, map[string]any{})); err != nil {
			return err
		}
		return nil
	case "state.dump":
		gometrics.StateDumps.Add(1)
		return ss.write(goprotocol.Success(msg.RequestID, s.model.Dump()))
	case "event.list":
		return s.eventList(ss, msg)
	case "debug.metrics":
		return ss.write(goprotocol.Success(msg.RequestID, s.metricsSnapshot()))
	case "debug.memory":
		modelMemory := s.model.MemoryProjection()
		exitedCount, exitedReplayBytes := s.registry.ExitedRetention()
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		return ss.write(goprotocol.Success(msg.RequestID, map[string]any{
			"heap_alloc_bytes":          memory.HeapAlloc,
			"heap_inuse_bytes":          memory.HeapInuse,
			"heap_idle_bytes":           memory.HeapIdle,
			"heap_released_bytes":       memory.HeapReleased,
			"terminal_count":            s.registry.Count(),
			"exited_terminal_count":     exitedCount,
			"exited_replay_bytes":       exitedReplayBytes,
			"scrollback_lines":          s.Config.Terminal.ScrollbackLines,
			"inactive_scrollback_lines": s.Config.Terminal.InactiveScrollbackLines,
			"retained_replay_bytes":     s.registry.RetainedReplayBytes(),
			"visible_cells":             modelMemory.VisibleCells,
			"surface_count":             modelMemory.SurfaceCount,
			"shape_cache_entries":       0,
			"image_cache_bytes":         0,
		}))
	case "connection.list":
		if s.uiSessionCount() > 0 {
			return s.forwardUI(ss, msg)
		}
		return ss.write(goprotocol.Success(msg.RequestID, map[string]any{
			"connections": []any{map[string]any{
				"id":                 uuid.MustParse("00000000-0000-0000-0000-000000000001"),
				"name":               "Local",
				"kind":               "local",
				"status":             "connected",
				"socket_path":        s.SocketPath,
				"remote_socket_path": nil,
				"destination":        nil,
			}},
		}))
	case "ui.keystroke", "ui.snapshot", "ui.content", "ui.click", "ui.drag", "ui.screenshot", "ui.wheel", "ui.menu":
		return s.forwardUI(ss, msg)
	case "pane.execute":
		return s.paneExecute(ss, msg)
	case "fs.list":
		return s.fsList(ss, msg)
	case "fs.stat":
		return s.fsStat(ss, msg)
	case "fs.read":
		return s.fsRead(ss, msg)
	case "terminal.replay", "terminal.snapshot":
		var p struct {
			TerminalID uuid.UUID `json:"terminal_id"`
		}
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return err
		}
		t, ok := s.registry.Get(p.TerminalID)
		if !ok {
			return errors.New("terminal not found")
		}
		return ss.write(goprotocol.Success(msg.RequestID, terminalReplayPayload(p.TerminalID, t)))
	case "terminal.attach":
		var p struct {
			TerminalID uuid.UUID `json:"terminal_id"`
		}
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return err
		}
		return s.attach(ss, msg.RequestID, p.TerminalID)
	case "terminal.detach":
		var p struct {
			TerminalID uuid.UUID `json:"terminal_id"`
		}
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return err
		}
		if cancel := ss.attachments[p.TerminalID]; cancel != nil {
			cancel()
			delete(ss.attachments, p.TerminalID)
		}
		return ss.write(goprotocol.Success(msg.RequestID, map[string]any{}))
	case "terminal.contains":
		return s.contains(ss, msg)
	case "terminal.wait_exit":
		return s.waitExit(ss, msg)
	case "command.dispatch":
		return s.command(ss, msg)
	case "operation.get", "operation.wait":
		var p struct {
			OperationID uuid.UUID `json:"operation_id"`
		}
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return err
		}
		s.opsMu.RLock()
		op, ok := s.ops[p.OperationID]
		s.opsMu.RUnlock()
		if !ok {
			return errors.New("operation not found")
		}
		return ss.write(goprotocol.Success(msg.RequestID, op))
	case "server.shutdown":
		if err := ss.write(goprotocol.Success(msg.RequestID, map[string]bool{"ack": true})); err != nil {
			return err
		}
		go s.Close()
		return nil
	default:
		return fmt.Errorf("unsupported method %q", msg.Method)
	}
}

func (s *Server) attach(ss *session, requestID uint64, id uuid.UUID) error {
	t, ok := s.registry.Get(id)
	if !ok {
		return errors.New("terminal not found")
	}
	if cancel := ss.attachments[id]; cancel != nil {
		cancel()
	}

	ch, done, cancel, overflowed := t.SubscribeWithOverflow()
	replay := t.Replay()
	var first *uint64
	var last uint64
	wire := make([]goprotocol.WireTerminalEvent, 0, len(replay))
	for i, ev := range replay {
		if i == 0 {
			v := ev.Seq
			first = &v
		}
		last = ev.Seq
		wire = append(wire, ev.Wire())
	}
	resp := terminalAttachResponse{
		TerminalID: id,
		FirstSeq:   first,
		LastSeq:    last,
		Size:       t.Size(),
		Replay:     wire,
	}
	var response any = resp
	if ss.browser {
		response = webAttachPayload(resp)
	}
	if err := ss.write(goprotocol.Success(requestID, response)); err != nil {
		cancel()
		return err
	}
	ss.attachments[id] = cancel

	go func() {
		defer cancel()
		defer func() {
			if overflowed() {
				if ss.terminalOnly {
					_ = ss.conn.Close()
				} else {
					params, _ := json.Marshal(map[string]any{"terminal_id": id, "message": "terminal output subscription exceeded its bounded queue"})
					_ = ss.write(goprotocol.WireMessage{Method: "push.terminal_error", Params: params})
				}
			}
		}()
		for {
			select {
			case ev, ok := <-ch:
				if !ok {
					return
				}
				gometrics.TerminalStreamEvents.Add(1)
				if ev.Kind == goprotocol.OutputEvent {
					gometrics.TerminalOutputBytesSent.Add(uint64(len(ev.Data)))
				}
				if err := ss.writeTerminal(id, ev); err != nil {
					return
				}
			case <-done:
				return
			}
		}
	}()
	return nil
}

func (s *Server) contains(ss *session, msg goprotocol.WireMessage) error {
	var p struct {
		TerminalID uuid.UUID `json:"terminal_id"`
		Text       string    `json:"text"`
		TimeoutMS  int       `json:"timeout_ms"`
	}
	if err := json.Unmarshal(msg.Params, &p); err != nil {
		return err
	}
	t, ok := s.registry.Get(p.TerminalID)
	if !ok {
		return ss.write(goprotocol.Failure(msg.RequestID, "TERMINAL_NOT_FOUND", "terminal not found"))
	}
	deadline := time.Now().Add(time.Duration(p.TimeoutMS) * time.Millisecond)
	for {
		replay := t.Replay()
		var all []byte
		for _, ev := range replay {
			if ev.Kind == goprotocol.OutputEvent {
				all = append(all, ev.Data...)
			}
		}
		if containsBytes(all, []byte(p.Text)) {
			return ss.write(goprotocol.Success(msg.RequestID, terminalReplayPayload(p.TerminalID, t)))
		}
		if replayExited(replay) {
			return ss.write(goprotocol.Failure(msg.RequestID, "TERMINAL_PROCESS_EXITED", "terminal exited before requested text appeared"))
		}
		if time.Now().After(deadline) {
			return ss.write(goprotocol.Failure(msg.RequestID, "TERMINAL_TIMEOUT", "terminal contains timed out"))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func containsBytes(haystack, needle []byte) bool {
	if len(needle) == 0 {
		return true
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		match := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func (s *Server) waitExit(ss *session, msg goprotocol.WireMessage) error {
	var p struct {
		TerminalID uuid.UUID `json:"terminal_id"`
		TimeoutMS  int       `json:"timeout_ms"`
	}
	if err := json.Unmarshal(msg.Params, &p); err != nil {
		return err
	}
	t, ok := s.registry.Get(p.TerminalID)
	if !ok {
		return ss.write(goprotocol.Failure(msg.RequestID, "TERMINAL_NOT_FOUND", "terminal not found"))
	}
	deadline := time.Now().Add(time.Duration(p.TimeoutMS) * time.Millisecond)
	for {
		replay := t.Replay()
		if replayExited(replay) {
			return ss.write(goprotocol.Success(msg.RequestID, terminalReplayPayload(p.TerminalID, t)))
		}
		if time.Now().After(deadline) {
			return ss.write(goprotocol.Failure(msg.RequestID, "TERMINAL_TIMEOUT", "terminal wait-exit timed out"))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func replayExited(replay []goprotocol.TerminalEvent) bool {
	return len(replay) > 0 && replay[len(replay)-1].Kind == goprotocol.ExitEvent
}

func terminalReplayPayload(id uuid.UUID, t *goterminal.Terminal) map[string]any {
	replay := t.Replay()
	wire := make([]goprotocol.WireTerminalEvent, 0, len(replay))
	var first *uint64
	var last uint64
	size := t.Size()
	process := any("running")
	for i, ev := range replay {
		if i == 0 {
			v := ev.Seq
			first = &v
			if ev.Kind == goprotocol.OutputEvent || ev.Kind == goprotocol.ResizeEvent {
				size = ev.Size
			}
		}
		last = ev.Seq
		wire = append(wire, ev.Wire())
		if ev.Kind == goprotocol.ExitEvent {
			process = map[string]any{"exited": map[string]any{"code": ev.Code}}
		}
	}
	return map[string]any{
		"terminal_id": id,
		"process":     process,
		"first_seq":   first,
		"last_seq":    last,
		"size":        size,
		"events":      wire,
	}
}

func (s *Server) addSession(ss *session) bool {
	s.sessionsMu.Lock()
	if s.guiDraining {
		s.sessionsMu.Unlock()
		return false
	}
	s.sessions[ss] = struct{}{}
	if s.focusedSession == nil {
		s.focusedSession = ss
	}
	s.sessionsMu.Unlock()
	s.notifySessionsChanged()
	return true
}

func (s *Server) releaseSession(ss *session, shutdownIfLast bool) bool {
	s.sessionsMu.Lock()
	_, registered := s.sessions[ss]
	delete(s.sessions, ss)
	if s.focusedSession == ss {
		s.focusedSession = nil
	}
	shutdown := registered && shutdownIfLast && len(s.sessions) == 0 && !s.webActive.Load()
	if shutdown {
		s.guiDraining = true
	}
	s.sessionsMu.Unlock()
	s.notifySessionsChanged()
	return shutdown
}

func (s *Server) dropSession(ss *session) {
	s.sessionsMu.Lock()
	delete(s.sessions, ss)
	if s.focusedSession == ss {
		s.focusedSession = nil
	}
	s.sessionsMu.Unlock()
	s.notifySessionsChanged()
}

func (s *Server) notifySessionsChanged() {
	select {
	case s.sessionsChanged <- struct{}{}:
	default:
	}
}

// Called after the owner's frame loop and session have finished. Other windows
// can keep using an embedded server without keeping its original GUI open.
func (s *Server) WaitForGUIRelease() {
	for {
		s.sessionsMu.Lock()
		empty := len(s.sessions) == 0 && !s.webActive.Load()
		if empty {
			s.guiDraining = true
		}
		s.sessionsMu.Unlock()
		if empty {
			return
		}
		select {
		case <-s.sessionsChanged:
		case <-s.closing:
			return
		}
	}
}

func (s *Server) uiSessionCount() int {
	s.sessionsMu.RLock()
	n := 0
	for ss := range s.sessions {
		if !ss.browser && !ss.tui {
			n++
		}
	}
	s.sessionsMu.RUnlock()
	return n
}

func (s *Server) pushSnapshot(ss *session) error {
	if ss.diagnostic {
		return nil
	}
	state := s.model.Dump()
	params, err := json.Marshal(state)
	if err != nil {
		return err
	}
	err = ss.write(goprotocol.WireMessage{
		BuildVariant:    s.Build,
		ProtocolVersion: goprotocol.ProtocolVersion,
		RequestID:       0,
		Method:          "push.snapshot",
		Params:          params,
	})
	if err == nil {
		gometrics.ModelSnapshotPushes.Add(1)
	}
	return err
}

func (s *Server) snapshotLoop(ss *session) {
	for {
		select {
		case <-ss.snapshotRequests:
			if err := s.pushSnapshot(ss); err != nil {
				return
			}
		case <-ss.done:
			return
		}
	}
}

func (s *Server) broadcastSnapshot() {
	s.sessionsMu.RLock()
	sessions := make([]*session, 0, len(s.sessions))
	for ss := range s.sessions {
		sessions = append(sessions, ss)
	}
	s.sessionsMu.RUnlock()
	for _, ss := range sessions {
		ss.requestSnapshot()
	}
}
