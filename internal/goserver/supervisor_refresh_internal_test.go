package goserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/SurTeam/Water/internal/gosupervisor"
	"github.com/google/uuid"
)

func TestRefreshSupervisorGenerationNoopWhenCurrent(t *testing.T) {
	socket := filepath.Join("/tmp", "water-go-refresh-"+uuid.NewString()+".sock")
	supervisor := gosupervisor.NewServer()
	if err := supervisor.Listen(socket); err != nil {
		t.Fatal(err)
	}
	defer supervisor.Close()

	server := NewWithConfig(filepath.Join(t.TempDir(), "server.sock"), goconfig.Default())
	if err := server.UseSupervisor(socket); err != nil {
		t.Fatal(err)
	}
	if err := server.refreshSupervisorGeneration(); err != nil {
		t.Fatal(err)
	}
	if got := SupervisorSocketForServer(server); got != socket {
		t.Fatalf("supervisor socket = %q, want %q", got, socket)
	}
	if len(server.legacySupervisorSockets) != 0 {
		t.Fatalf("unexpected legacy supervisors %v", server.legacySupervisorSockets)
	}
}

func TestIsSupervisorGenerationSocket(t *testing.T) {
	base := "/tmp/water-pty-release-501-2d037495851bac40.sock"
	cases := []struct {
		candidate string
		want      bool
	}{
		{base, true},
		{base + ".022e21ff", true},
		{base + ".f3f12973", true},
		{base + ".new", true},
		{base + ".lock", false},
		{base + ".022e21f", false},
		{base + ".022e21ff0", false},
		{base + ".022E21FF", false},
		{base + ".zzzzzzzz", false},
		{"/tmp/water-pty-release-501-aaaaaaaaaaaaaaaa.sock", false},
		{"/tmp/water-pty-dev-501-2d037495851bac40.sock.022e21ff", false},
		{"/var/tmp/water-pty-release-501-2d037495851bac40.sock.022e21ff", false},
	}
	for _, tc := range cases {
		if got := isSupervisorGenerationSocket(base, tc.candidate); got != tc.want {
			t.Errorf("isSupervisorGenerationSocket(%q, %q) = %v, want %v", base, tc.candidate, got, tc.want)
		}
	}

	// Long base paths (>91 chars) get truncated by supervisorGenerationSocket.
	longBase := "/tmp/" + strings.Repeat("a", 86) + ".sock" // 96 chars
	gen := generationSocketWithHash(longBase, "seed")
	if !isSupervisorGenerationSocket(longBase, gen) {
		t.Fatalf("truncated generation socket %q not matched for %q", gen, longBase)
	}
	if !isSupervisorGenerationSocket(longBase, longBase[:96]+".new") {
		t.Fatalf("truncated .new socket not matched for %q", longBase)
	}
}

func startInProcessSupervisor(t *testing.T, socket string) *gosupervisor.Server {
	t.Helper()
	sup := gosupervisor.NewServer()
	if err := sup.Listen(socket); err != nil {
		t.Fatalf("listen supervisor %s: %v", socket, err)
	}
	t.Cleanup(func() { _ = sup.Close() })
	return sup
}

func spawnTestSupervisedPane(t *testing.T, socket string, paneID uuid.UUID, cwd string) int {
	t.Helper()
	client, err := gosupervisor.Dial(socket)
	if err != nil {
		t.Fatalf("dial %s: %v", socket, err)
	}
	defer client.Close()
	pid, _, err := client.Spawn(gosupervisor.SpawnSpec{
		ID:      paneID,
		Program: "/bin/sh",
		Args:    []string{"-c", "sleep 30"},
		Cwd:     cwd,
		Size:    struct{ Lines, Columns uint16 }{Lines: 24, Columns: 80},
	})
	if err != nil {
		t.Fatalf("spawn %s on %s: %v", paneID, socket, err)
	}
	return pid
}

func waitSupervisorDone(t *testing.T, sup *gosupervisor.Server, name string) {
	t.Helper()
	select {
	case <-sup.Done():
	case <-time.After(3 * time.Second):
		t.Fatalf("%s supervisor did not shut down", name)
	}
}

func makeRecoveryLayout(cwd string, paneIDs ...uuid.UUID) gomodel.RecoveryLayout {
	wsID := uuid.New()
	tabs := make([]gomodel.RecoveryTab, 0, len(paneIDs))
	for _, paneID := range paneIDs {
		tabs = append(tabs, gomodel.RecoveryTab{
			ID:         uuid.New(),
			Title:      "tab",
			ActivePane: paneID,
			Tree: &gomodel.RecoveryNode{
				PaneID:    paneID,
				SurfaceID: uuid.New(),
				Terminal:  true,
				CWD:       cwd,
				Size:      goprotocol.TerminalSize{Columns: 80, Lines: 24},
			},
		})
	}
	return gomodel.RecoveryLayout{
		Schema:          gomodel.RecoverySchema,
		ID:              uuid.New(),
		SourceInstance:  uuid.NewString(),
		ActiveWorkspace: &wsID,
		Workspaces: []gomodel.RecoveryWorkspace{{
			ID:        wsID,
			Title:     "ws",
			ActiveTab: &tabs[0].ID,
			Tabs:      tabs,
		}},
	}
}

func TestMultiGenerationSupervisorResumesAcrossGenerationsAndReapsEmpty(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "water-gen-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	base := filepath.Join(tmpDir, "pty.sock")
	gen1Sock := base + ".11111111"
	gen2Sock := base + ".22222222"

	// Gen0 (base) is stale and EMPTY (like a leftover initial supervisor after upgrades).
	// Gen1 and Gen2 are stale and hold live panes.
	gen0 := startInProcessSupervisor(t, base)
	gen1 := startInProcessSupervisor(t, gen1Sock)
	gen2 := startInProcessSupervisor(t, gen2Sock)

	now := time.Now()
	_ = os.Chtimes(base, now.Add(-3*time.Minute), now.Add(-3*time.Minute))
	_ = os.Chtimes(gen1Sock, now.Add(-2*time.Minute), now.Add(-2*time.Minute))
	_ = os.Chtimes(gen2Sock, now.Add(-1*time.Minute), now.Add(-1*time.Minute))

	pane1 := uuid.New()
	pane2 := uuid.New()
	pid1 := spawnTestSupervisedPane(t, gen1Sock, pane1, tmpDir)
	pid2 := spawnTestSupervisedPane(t, gen2Sock, pane2, tmpDir)

	var startedMu sync.Mutex
	var started []*gosupervisor.Server
	origReplaced := checkBinaryReplaced
	origStart := startSupervisorFunc
	checkBinaryReplaced = func(int, string) (bool, error) { return true, nil }
	startSupervisorFunc = func(socket, _ string) error {
		sup := gosupervisor.NewServer()
		if err := sup.Listen(socket); err != nil {
			return err
		}
		startedMu.Lock()
		started = append(started, sup)
		startedMu.Unlock()
		return nil
	}
	t.Cleanup(func() {
		checkBinaryReplaced = origReplaced
		startSupervisorFunc = origStart
		startedMu.Lock()
		for _, sup := range started {
			_ = sup.Close()
		}
		startedMu.Unlock()
	})
	t.Setenv("WATER_PTY_SUPERVISOR_SOCKET", base)

	cfg := goconfig.Default()
	cfg.Shell.Program = "/bin/sh"
	cfg.Shell.Args = []string{"-c", "sleep 30"}
	srv := NewWithConfig(filepath.Join(tmpDir, "server.sock"), cfg)
	if err := srv.EnableSupervisor(); err != nil {
		t.Fatalf("EnableSupervisor: %v", err)
	}
	defer func() {
		srv.preserveSupervisor.Store(true)
		_ = srv.Close()
	}()

	// Empty stale gen0 on base must be shut down immediately, freeing base for the new supervisor.
	waitSupervisorDone(t, gen0, "gen0")
	if got := SupervisorSocketForServer(srv); got != base {
		t.Fatalf("current supervisor socket = %q, want freed base %q", got, base)
	}

	// Restore layout containing panes from BOTH gen1 and gen2: both must resume with unchanged PIDs.
	layout := makeRecoveryLayout(tmpDir, pane1, pane2)
	if err := srv.restoreLayout(layout); err != nil {
		t.Fatalf("restoreLayout: %v", err)
	}

	tid1, ok := srv.model.TerminalForPane(pane1)
	if !ok {
		t.Fatal("pane1 terminal missing after restore")
	}
	term1, ok := srv.registry.Get(tid1)
	if !ok || term1.SupervisorSocket() != gen1Sock || term1.PID() != pid1 {
		t.Fatalf("pane1 did not resume from gen1: sock=%q pid=%d want sock=%q pid=%d", term1.SupervisorSocket(), term1.PID(), gen1Sock, pid1)
	}

	tid2, ok := srv.model.TerminalForPane(pane2)
	if !ok {
		t.Fatal("pane2 terminal missing after restore")
	}
	term2, ok := srv.registry.Get(tid2)
	if !ok || term2.SupervisorSocket() != gen2Sock || term2.PID() != pid2 {
		t.Fatalf("pane2 did not resume from gen2: sock=%q pid=%d want sock=%q pid=%d", term2.SupervisorSocket(), term2.PID(), gen2Sock, pid2)
	}

	// Closing the last pane in gen1 must reap gen1 automatically while leaving gen2 alive.
	raw, _ := json.Marshal(map[string]any{"type": "pane.close", "pane_id": pane1})
	if _, rpcErr := srv.executeCommand("pane.close", raw); rpcErr != nil {
		t.Fatalf("pane.close pane1: %v", rpcErr)
	}
	waitSupervisorDone(t, gen1, "gen1")

	select {
	case <-gen2.Done():
		t.Fatal("gen2 shut down while pane2 was still live")
	default:
	}

	// Ordinary close must shut down current AND all remaining legacy supervisors (gen2).
	srv.preserveSupervisor.Store(false)
	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	waitSupervisorDone(t, gen2, "gen2")
	startedMu.Lock()
	for _, sup := range started {
		waitSupervisorDone(t, sup, "current")
	}
	startedMu.Unlock()
}

func TestMultiGenerationDuplicatePanePicksNewestAndPrunesOrphans(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "water-dup-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	base := filepath.Join(tmpDir, "pty.sock")
	// Use lexicographically reversed suffixes (.ffffffff older, .11111111 newer)
	// to prove timestamp ordering beats socket-name ordering.
	olderSock := base + ".ffffffff"
	newerSock := base + ".11111111"

	older := startInProcessSupervisor(t, olderSock)
	newer := startInProcessSupervisor(t, newerSock)
	now := time.Now()
	_ = os.Chtimes(olderSock, now.Add(-2*time.Minute), now.Add(-2*time.Minute))
	_ = os.Chtimes(newerSock, now.Add(-1*time.Minute), now.Add(-1*time.Minute))

	paneID := uuid.New()
	orphanID := uuid.New()
	oldPID := spawnTestSupervisedPane(t, olderSock, paneID, tmpDir)
	_ = spawnTestSupervisedPane(t, olderSock, orphanID, tmpDir)
	newPID := spawnTestSupervisedPane(t, newerSock, paneID, tmpDir)
	if oldPID == newPID {
		t.Fatalf("expected distinct child PIDs, got %d", oldPID)
	}
	var startedMu sync.Mutex
	var started []*gosupervisor.Server
	origReplaced := checkBinaryReplaced
	origStart := startSupervisorFunc
	checkBinaryReplaced = func(int, string) (bool, error) { return true, nil }
	startSupervisorFunc = func(socket, _ string) error {
		sup := gosupervisor.NewServer()
		if err := sup.Listen(socket); err != nil {
			return err
		}
		startedMu.Lock()
		started = append(started, sup)
		startedMu.Unlock()
		return nil
	}
	t.Cleanup(func() {
		checkBinaryReplaced = origReplaced
		startSupervisorFunc = origStart
		startedMu.Lock()
		for _, sup := range started {
			_ = sup.Close()
		}
		startedMu.Unlock()
	})
	t.Setenv("WATER_PTY_SUPERVISOR_SOCKET", base)

	cfg := goconfig.Default()
	cfg.Shell.Program = "/bin/sh"
	cfg.Shell.Args = []string{"-c", "sleep 30"}
	srv := NewWithConfig(filepath.Join(tmpDir, "server.sock"), cfg)
	if err := srv.EnableSupervisor(); err != nil {
		t.Fatalf("EnableSupervisor: %v", err)
	}
	defer func() { _ = srv.Close() }()

	if err := srv.restoreLayout(makeRecoveryLayout(tmpDir, paneID)); err != nil {
		t.Fatalf("restoreLayout: %v", err)
	}
	tid, ok := srv.model.TerminalForPane(paneID)
	if !ok {
		t.Fatal("pane missing after restore")
	}
	term, ok := srv.registry.Get(tid)
	if !ok || term.SupervisorSocket() != newerSock || term.PID() != newPID {
		t.Fatalf("expected newest supervisor %q pid %d, got %q pid %d", newerSock, newPID, term.SupervisorSocket(), term.PID())
	}

	// The shadowed older supervisor holds zero adopted terminals and must be pruned cleanly.
	waitSupervisorDone(t, older, "older-shadowed")

	select {
	case <-newer.Done():
		t.Fatal("newer supervisor shut down unexpectedly")
	default:
	}
}

func TestFailedRecoveryRollbackPreservesResumedSupervisorTerminal(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "water-rollback-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	supSock := filepath.Join(tmpDir, "pty.sock")
	_ = startInProcessSupervisor(t, supSock)
	pane1 := uuid.New()
	pane2 := uuid.New()
	pid1 := spawnTestSupervisedPane(t, supSock, pane1, tmpDir)

	cfg := goconfig.Default()
	cfg.Shell.Program = "/bin/sh"
	cfg.Shell.Args = []string{"-c", "sleep 30"}
	srv := NewWithConfig(filepath.Join(tmpDir, "server.sock"), cfg)
	if err := srv.UseSupervisor(supSock); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()

	bad := makeRecoveryLayout(tmpDir, pane1, pane2)
	bad.Workspaces[0].Tabs[1].Tree.CWD = filepath.Join(tmpDir, "does-not-exist")
	if err := srv.restoreLayout(bad); err == nil {
		t.Fatal("expected restoreLayout to fail on missing directory")
	}
	if srv.registry.Count() != 0 {
		t.Fatalf("rollback left %d terminals in registry", srv.registry.Count())
	}

	// Retry with valid directory: pane1 must still resume with its original PID.
	good := makeRecoveryLayout(tmpDir, pane1, pane2)
	if err := srv.restoreLayout(good); err != nil {
		t.Fatalf("retry restoreLayout: %v", err)
	}
	tid1, ok := srv.model.TerminalForPane(pane1)
	if !ok {
		t.Fatal("pane1 missing after retry")
	}
	term1, ok := srv.registry.Get(tid1)
	if !ok || term1.PID() != pid1 {
		t.Fatalf("pane1 was killed during rollback: pid=%d want %d", term1.PID(), pid1)
	}
}

func TestLegacySupervisorReapedWhenLastProcessExitsNaturally(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "water-exit-reap-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	base := filepath.Join(tmpDir, "pty.sock")
	legacySock := base + ".12345678"
	legacy := startInProcessSupervisor(t, legacySock)

	paneID := uuid.New()
	client, err := gosupervisor.Dial(legacySock)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = client.Spawn(gosupervisor.SpawnSpec{
		ID:      paneID,
		Program: "/bin/sh",
		Args:    []string{"-c", "read _"},
		Cwd:     tmpDir,
		Size:    struct{ Lines, Columns uint16 }{Lines: 24, Columns: 80},
	})
	_ = client.Close()
	if err != nil {
		t.Fatal(err)
	}

	var startedMu sync.Mutex
	var started []*gosupervisor.Server
	origReplaced := checkBinaryReplaced
	origStart := startSupervisorFunc
	checkBinaryReplaced = func(int, string) (bool, error) { return true, nil }
	startSupervisorFunc = func(socket, _ string) error {
		sup := gosupervisor.NewServer()
		if err := sup.Listen(socket); err != nil {
			return err
		}
		startedMu.Lock()
		started = append(started, sup)
		startedMu.Unlock()
		return nil
	}
	t.Cleanup(func() {
		checkBinaryReplaced = origReplaced
		startSupervisorFunc = origStart
		startedMu.Lock()
		for _, sup := range started {
			_ = sup.Close()
		}
		startedMu.Unlock()
	})
	t.Setenv("WATER_PTY_SUPERVISOR_SOCKET", base)

	cfg := goconfig.Default()
	cfg.Shell.Program = "/bin/sh"
	cfg.Shell.Args = []string{"-c", "sleep 30"}
	srv := NewWithConfig(filepath.Join(tmpDir, "server.sock"), cfg)
	if err := srv.EnableSupervisor(); err != nil {
		t.Fatalf("EnableSupervisor: %v", err)
	}
	defer func() { _ = srv.Close() }()

	if err := srv.restoreLayout(makeRecoveryLayout(tmpDir, paneID)); err != nil {
		t.Fatalf("restoreLayout: %v", err)
	}

	// Send newline so `read _` finishes and the shell exits naturally.
	raw, _ := json.Marshal(map[string]any{"type": "terminal.send_text", "pane_id": paneID, "text": "\n"})
	if _, rpcErr := srv.executeCommand("terminal.send_text", raw); rpcErr != nil {
		t.Fatalf("terminal.send_text: %v", rpcErr)
	}
	waitSupervisorDone(t, legacy, "legacy-after-natural-exit")
}
