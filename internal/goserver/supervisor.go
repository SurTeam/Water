package goserver

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/SurTeam/Water/internal/gobuild"
	"github.com/SurTeam/Water/internal/goplatform"
	"github.com/SurTeam/Water/internal/gosupervisor"
	"github.com/google/uuid"
)

// ErrSupervisorEndpointUncertain means a previously available endpoint
// cannot safely be classified or attached. Starting in-process shells in this
// situation could discard live PTYs that should remain recoverable.
var ErrSupervisorEndpointUncertain = errors.New("PTY supervisor endpoint is uncertain")

var (
	checkBinaryReplaced = goplatform.RunningBinaryReplaced
	startSupervisorFunc = startSupervisor
)

// supervisorSocketPath keeps one supervisor per user and build variant, so a
// restarted server finds the terminals its predecessor created.
func supervisorSocketPath() string {
	if explicit := os.Getenv("WATER_PTY_SUPERVISOR_SOCKET"); explicit != "" {
		return explicit
	}
	dir := goplatform.RuntimeDirectory()
	if len(dir) > 24 && runtime.GOOS != "windows" {
		dir = "/tmp"
	}
	return filepath.Join(dir, fmt.Sprintf("water-go-pty-%s-%s.sock", gobuild.Variant, goplatform.UserToken()))
}

// EnableSupervisor makes this server own terminals through a PTY supervisor.
// When the supervisor is not running it is started detached, so it survives the
// server and keeps the programs inside panes alive across upgrades.
func (s *Server) EnableSupervisor() error {
	socket := supervisorSocketPath()
	if os.Getenv("WATER_PTY_SUPERVISOR_SOCKET") == "" {
		// Independent servers must never terminate each other's terminals.
		identity := sha256.Sum256([]byte(s.SocketPath))
		legacy := socket
		socket = filepath.Join(filepath.Dir(socket), fmt.Sprintf("water-pty-%s-%s-%x.sock", gobuild.Variant, goplatform.UserToken(), identity[:8]))
		// Preserve upgrades from the legacy shared supervisor. Close only this
		// server's panes there; another old server may still own other panes.
		if client, err := gosupervisor.Dial(legacy); err == nil {
			_ = client.Close()
			socket = legacy
			s.sharedSupervisor = true
		}
	}
	s.supervisorBaseSocket = socket
	current, legacySockets, legacyOwners, err := ensureSupervisor(socket, s.sharedSupervisor)
	if err != nil {
		return err
	}
	if err := s.registry.AttachSupervisors(current, legacyOwners); err != nil {
		return fmt.Errorf("%w: attach supervisor: %v", ErrSupervisorEndpointUncertain, err)
	}
	s.supervisorSocket = current
	s.legacySupervisorSockets = legacySockets
	return nil
}

// EnableSupervisorFromEnv enables the supervisor unless WATER_PTY_SUPERVISOR is
// "off". Both the standalone server and the server a GUI embeds call this, so a
// local restart resumes panes the same way a remote upgrade does.
func (s *Server) EnableSupervisorFromEnv() error {
	if os.Getenv("WATER_PTY_SUPERVISOR") == "off" {
		return nil
	}
	return s.EnableSupervisor()
}

// refreshSupervisorGeneration re-runs the macOS binary-replacement check for a
// server that stayed alive across an in-place upgrade. New shells move to a
// supervisor started from the current binary; existing pane ids stay on their
// previous supervisors so recovery can still resume them.
func (s *Server) refreshSupervisorGeneration() error {
	if s.supervisorSocket == "" || os.Getenv("WATER_PTY_SUPERVISOR") == "off" {
		return nil
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if s.supervisorSocket == "" {
		return nil
	}
	base := s.supervisorBaseSocket
	if base == "" {
		base = s.supervisorSocket
	}
	current, legacySockets, legacyOwners, err := ensureSupervisor(base, s.sharedSupervisor)
	if err != nil {
		return err
	}
	if current == s.supervisorSocket && slices.Equal(legacySockets, s.legacySupervisorSockets) {
		return nil
	}
	if err := s.registry.AttachSupervisors(current, legacyOwners); err != nil {
		return err
	}
	s.supervisorSocket = current
	s.legacySupervisorSockets = legacySockets
	return nil
}

// UseSupervisor attaches to an already running supervisor socket. Tests start the
// supervisor in-process because the test binary is not water-server.
func (s *Server) UseSupervisor(socket string) error {
	if err := s.registry.AttachSupervisor(socket); err != nil {
		return err
	}
	s.supervisorBaseSocket = socket
	s.supervisorSocket = socket
	s.legacySupervisorSockets = nil
	return nil
}

type probedSupervisor struct {
	socket      string
	pid         int
	replaced    bool
	startedAt   time.Time
	socketMtime time.Time
	liveIDs     []string
}

// ensureSupervisor discovers all live supervisor generations belonging to base,
// selects or starts the supervisor for new shells, reaps empty stale
// generations, and maps each live legacy pane id to its newest owning
// supervisor so multi-upgrade restarts never lose running PTYs.
func ensureSupervisor(base string, shared bool) (current string, legacySockets []string, legacyOwners map[string]string, err error) {
	executable, execErr := supervisorExecutable()
	var currentGen string
	if execErr == nil {
		currentGen = supervisorGenerationSocket(base, executable)
	}

	candidates := discoverSupervisorSockets(base, currentGen)
	probed := make([]probedSupervisor, 0, len(candidates))
	for _, sock := range candidates {
		client, dialErr := gosupervisor.Dial(sock)
		if dialErr != nil {
			// A timeout, permission error or busy listener is not evidence
			// that a supervisor is dead. Never start another over its socket.
			if goplatform.ConnectionRefused(dialErr) {
				goplatform.RemoveStaleOwnedSocket(sock)
				continue
			}
			if errors.Is(dialErr, os.ErrNotExist) {
				continue
			}
			return "", nil, nil, fmt.Errorf("%w: probe %s: %v", ErrSupervisorEndpointUncertain, sock, dialErr)
		}
		execPath, pid, execInfoErr := client.Executable()
		replaced := supervisorReplacedInfo(execPath, pid, execInfoErr, executable, execErr)
		terms, listErr := client.List()
		_ = client.Close()
		if listErr != nil {
			return "", nil, nil, fmt.Errorf("%w: list %s: %v", ErrSupervisorEndpointUncertain, sock, listErr)
		}

		var startedAt, socketMtime time.Time
		if info, statErr := os.Stat(sock); statErr == nil {
			socketMtime = info.ModTime()
		}
		if pid > 0 {
			if ts, tsErr := goplatform.ProcessStartTime(pid); tsErr == nil {
				startedAt = ts
			}
		}
		if startedAt.IsZero() {
			startedAt = socketMtime
		}

		var liveIDs []string
		for _, term := range terms {
			if !term.Exited {
				liveIDs = append(liveIDs, term.ID)
			}
		}
		probed = append(probed, probedSupervisor{
			socket:      sock,
			pid:         pid,
			replaced:    replaced,
			startedAt:   startedAt,
			socketMtime: socketMtime,
			liveIDs:     liveIDs,
		})
	}

	// Order oldest to newest so a newer supervisor always wins if an older
	// buggy version left a duplicate pane id behind.
	sort.Slice(probed, func(i, j int) bool {
		if !probed[i].startedAt.Equal(probed[j].startedAt) {
			return probed[i].startedAt.Before(probed[j].startedAt)
		}
		if !probed[i].socketMtime.Equal(probed[j].socketMtime) {
			return probed[i].socketMtime.Before(probed[j].socketMtime)
		}
		if (probed[i].socket == base) != (probed[j].socket == base) {
			return probed[i].socket == base
		}
		return probed[i].socket < probed[j].socket
	})

	currentIdx := -1
	for i := len(probed) - 1; i >= 0; i-- {
		if !probed[i].replaced {
			currentIdx = i
			break
		}
	}

	occupied := make(map[string]bool, len(probed))
	legacyOwners = make(map[string]string)
	for i, p := range probed {
		if i == currentIdx {
			occupied[p.socket] = true
			continue
		}
		if len(p.liveIDs) == 0 && !(shared && p.socket == base) {
			if shutdownSupervisorSocket(p.socket) == nil {
				continue
			}
		}
		legacySockets = append(legacySockets, p.socket)
		occupied[p.socket] = true
		for _, id := range p.liveIDs {
			legacyOwners[id] = p.socket
		}
	}

	if currentIdx >= 0 {
		current = probed[currentIdx].socket
		for _, id := range probed[currentIdx].liveIDs {
			delete(legacyOwners, id)
		}
		if len(legacyOwners) == 0 {
			legacyOwners = nil
		}
		return current, legacySockets, legacyOwners, nil
	}

	next := base
	if occupied[base] {
		if execErr != nil {
			return "", nil, nil, execErr
		}
		next = currentGen
		if next == "" || next == base || occupied[next] {
			next = uniqueGenerationSocket(base, executable, occupied)
		}
	}
	if err := startSupervisorFunc(next, executable); err != nil {
		if len(occupied) != 0 {
			return "", nil, nil, fmt.Errorf("%w: replacement supervisor: %v", ErrSupervisorEndpointUncertain, err)
		}
		return "", nil, nil, err
	}
	if len(legacyOwners) == 0 {
		legacyOwners = nil
	}
	return next, legacySockets, legacyOwners, nil
}

func discoverSupervisorSockets(base, currentGen string) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(path string) {
		if path == "" {
			return
		}
		if _, ok := seen[path]; ok {
			return
		}
		seen[path] = struct{}{}
		out = append(out, path)
	}
	add(base)
	add(currentGen)
	dir := filepath.Dir(base)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		full := filepath.Join(dir, entry.Name())
		if isSupervisorGenerationSocket(base, full) {
			add(full)
		}
	}
	return out
}

func isSupervisorGenerationSocket(base, candidate string) bool {
	if candidate == base {
		return true
	}
	if filepath.Dir(candidate) != filepath.Dir(base) {
		return false
	}
	newPrefix := base
	if len(newPrefix)+4 > 100 {
		newPrefix = newPrefix[:96]
	}
	if candidate == newPrefix+".new" {
		return true
	}
	hexPrefix := base
	if len(hexPrefix)+9 > 100 {
		hexPrefix = hexPrefix[:91]
	}
	if strings.HasPrefix(candidate, hexPrefix+".") {
		return isEightHexDigits(candidate[len(hexPrefix)+1:])
	}
	return false
}

func isEightHexDigits(s string) bool {
	if len(s) != 8 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func hasLiveTerminals(terms []gosupervisor.ListedTerminal) bool {
	for _, term := range terms {
		if !term.Exited {
			return true
		}
	}
	return false
}

func shutdownSupervisorSocket(socket string) error {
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
	if err := client.Shutdown(); err != nil {
		return err
	}
	return nil
}

// supervisorGenerationSocket names the supervisor for this exact binary, so the
// next in-place upgrade does not keep using the previous generation.
func supervisorGenerationSocket(base, executable string) string {
	info, err := os.Stat(executable)
	if err != nil {
		prefix := base
		if len(prefix)+4 > 100 {
			prefix = prefix[:96]
		}
		return prefix + ".new"
	}
	return generationSocketWithHash(base, fmt.Sprintf("%s:%d:%d", executable, info.ModTime().UnixNano(), info.Size()))
}

func uniqueGenerationSocket(base, executable string, occupied map[string]bool) string {
	seed := time.Now().UnixNano()
	for i := 0; i < 64; i++ {
		candidate := generationSocketWithHash(base, fmt.Sprintf("%s:%d:%d", executable, seed, i))
		if candidate != base && !occupied[candidate] {
			return candidate
		}
	}
	return generationSocketWithHash(base, uuid.NewString())
}

func generationSocketWithHash(base, material string) string {
	sum := sha256.Sum256([]byte(material))
	ext := "." + hex.EncodeToString(sum[:4])
	next := base + ext
	if len(next) > 100 {
		keep := 100 - len(ext)
		if keep < 1 {
			keep = 1
		}
		next = base[:keep] + ext
	}
	return next
}

func startSupervisor(socket, executable string) error {
	if executable == "" {
		var err error
		executable, err = supervisorExecutable()
		if err != nil {
			return err
		}
	}
	command := exec.Command(executable, "--pty-supervisor", "--socket", socket)
	command.Env = os.Environ()
	command.Stdin = nil
	command.Stdout = nil
	command.Stderr = nil
	// A new session detaches the supervisor from this server's process group, so
	// stopping the server cannot signal the programs it is holding.
	goplatform.Detach(command)
	if err := command.Start(); err != nil {
		return err
	}
	go func() { _ = command.Wait() }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if client, err := gosupervisor.Dial(socket); err == nil {
			_ = client.Close()
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errors.New("PTY supervisor did not become ready")
}

// supervisorReplacedInfo reports whether the running supervisor's binary
// changed after that process started. A supervisor that cannot identify itself
// is older than this check and is treated as replaced.
func supervisorReplacedInfo(executable string, pid int, execInfoErr error, currentExecutable string, currentErr error) bool {
	if execInfoErr != nil || executable == "" || pid <= 0 {
		return true
	}
	if currentErr == nil && currentExecutable != "" && executable != currentExecutable {
		// A different helper path is a migration, not the running executable.
		// Keep live panes on the old supervisor and start the new helper.
		// Resolve equivalent symlink spellings before treating it as a change.
		previous, oldErr := filepath.EvalSymlinks(executable)
		current, newErr := filepath.EvalSymlinks(currentExecutable)
		if oldErr != nil || newErr != nil || previous != current {
			return true
		}
		executable = currentExecutable
	}
	replaced, err := checkBinaryReplaced(pid, executable)
	return err != nil || replaced
}

// dropLegacySupervisor removes socket from this server's tracked legacy list.
func (s *Server) dropLegacySupervisor(socket string) {
	s.lifecycleMu.Lock()
	var filtered []string
	for _, candidate := range s.legacySupervisorSockets {
		if candidate != socket {
			filtered = append(filtered, candidate)
		}
	}
	s.legacySupervisorSockets = filtered
	s.lifecycleMu.Unlock()
	s.registry.ForgetLegacySupervisor(socket)
}

func (s *Server) canReapLegacySupervisorLocked(socket string, exclude ...uuid.UUID) bool {
	if socket == "" || socket == s.supervisorSocket {
		return false
	}
	if s.preserveSupervisor.Load() || s.recoveryActive() {
		return false
	}
	if s.sharedSupervisor && socket == s.supervisorBaseSocket {
		return false
	}
	if !slices.Contains(s.legacySupervisorSockets, socket) {
		return false
	}
	return !s.registry.HasLiveTerminalOnSupervisor(socket, exclude...)
}

// maybeReapLegacySupervisor shuts down a non-shared legacy supervisor once its
// last live terminal closes or exits, so old supervisor processes do not linger.
func (s *Server) maybeReapLegacySupervisor(socket string, exclude ...uuid.UUID) {
	s.lifecycleMu.Lock()
	eligible := s.canReapLegacySupervisorLocked(socket, exclude...)
	s.lifecycleMu.Unlock()
	if !eligible {
		return
	}
	go func() {
		for attempt := 0; attempt < 2; attempt++ {
			if attempt > 0 {
				select {
				case <-s.closing:
					return
				case <-time.After(50 * time.Millisecond):
				}
			}
			select {
			case <-s.closing:
				return
			default:
			}
			s.lifecycleMu.Lock()
			ok := s.canReapLegacySupervisorLocked(socket, exclude...)
			s.lifecycleMu.Unlock()
			if !ok {
				return
			}
			client, err := gosupervisor.Dial(socket)
			if err != nil {
				if goplatform.ConnectionRefused(err) {
					goplatform.RemoveStaleOwnedSocket(socket)
					s.dropLegacySupervisor(socket)
				} else if errors.Is(err, os.ErrNotExist) {
					s.dropLegacySupervisor(socket)
				}
				return
			}
			terms, listErr := client.List()
			if listErr != nil {
				_ = client.Close()
				return
			}
			if hasLiveTerminals(terms) {
				_ = client.Close()
				continue
			}
			s.lifecycleMu.Lock()
			stillOK := s.canReapLegacySupervisorLocked(socket, exclude...)
			s.lifecycleMu.Unlock()
			if !stillOK {
				_ = client.Close()
				return
			}
			if err := client.Shutdown(); err == nil {
				s.dropLegacySupervisor(socket)
			}
			_ = client.Close()
			return
		}
	}()
}

// pruneOrphanedLegacyTerminals closes unreachable terminals left behind in
// non-shared legacy supervisors after a recovery restore commits, and shuts
// down any legacy supervisor that no longer holds an adopted live terminal.
func (s *Server) pruneOrphanedLegacyTerminals(adopted map[string]map[string]struct{}) {
	s.lifecycleMu.Lock()
	if s.preserveSupervisor.Load() || len(s.legacySupervisorSockets) == 0 {
		s.lifecycleMu.Unlock()
		return
	}
	legacy := append([]string(nil), s.legacySupervisorSockets...)
	current := s.supervisorSocket
	base := s.supervisorBaseSocket
	shared := s.sharedSupervisor
	s.lifecycleMu.Unlock()

	for _, sock := range legacy {
		select {
		case <-s.closing:
			return
		default:
		}
		if s.preserveSupervisor.Load() {
			return
		}
		if sock == "" || sock == current || (shared && sock == base) {
			continue
		}
		client, err := gosupervisor.Dial(sock)
		if err != nil {
			if goplatform.ConnectionRefused(err) {
				goplatform.RemoveStaleOwnedSocket(sock)
				s.dropLegacySupervisor(sock)
			} else if errors.Is(err, os.ErrNotExist) {
				s.dropLegacySupervisor(sock)
			}
			continue
		}
		terms, listErr := client.List()
		if listErr != nil {
			_ = client.Close()
			continue
		}
		keep := adopted[sock]
		keptLive := 0
		var orphans []uuid.UUID
		for _, term := range terms {
			if term.Exited {
				continue
			}
			if _, ok := keep[term.ID]; ok {
				keptLive++
				continue
			}
			if id, parseErr := uuid.Parse(term.ID); parseErr == nil {
				orphans = append(orphans, id)
			}
		}
		if keptLive == 0 {
			if !s.preserveSupervisor.Load() && !s.registry.HasLiveTerminalOnSupervisor(sock) {
				if err := client.Shutdown(); err == nil {
					s.dropLegacySupervisor(sock)
				}
			}
			_ = client.Close()
			continue
		}
		for _, id := range orphans {
			_ = client.CloseTerminal(id)
		}
		_ = client.Close()
	}
}

// detachSupervisorOnClose releases terminals without terminating their programs.
func (s *Server) detachSupervisor() {
	if s.supervisorSocket == "" {
		return
	}
	s.registry.DetachSupervisor()
}

// SupervisorSocketForTest reports the socket a supervised server uses.
func SupervisorSocketForTest() string { return supervisorSocketPath() }

// SupervisorSocketForServer reports the socket that owns newly created shells.
func SupervisorSocketForServer(s *Server) string { return s.supervisorSocket }

// supervisorExecutable finds a binary that serves the supervisor role. A GUI
// embeds the server in its own process, so its own executable may not accept
// --pty-supervisor; the standalone server next to it does.
func supervisorExecutable() (string, error) {
	if explicit := os.Getenv("WATER_SUPERVISOR_EXECUTABLE"); explicit != "" {
		return explicit, nil
	}
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	names := []string{"water-pty", "water-server"}
	if gobuild.Variant == "dev" {
		names = []string{"water-pty-dev", "water-srv-dev", "water-server"}
	}
	for _, name := range names {
		candidate := filepath.Join(filepath.Dir(self), goplatform.ExecutableName(name))
		info, statErr := os.Stat(candidate)
		if statErr == nil && !info.IsDir() && (runtime.GOOS == "windows" || info.Mode()&0o111 != 0) {
			return candidate, nil
		}
	}
	return self, nil
}
