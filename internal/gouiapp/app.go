package gouiapp

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/SurTeam/Water/internal/goplatform"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hajimehoshi/ebiten/v2"

	"github.com/SurTeam/Water/internal/gobuild"
	"github.com/SurTeam/Water/internal/goclient"
	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/SurTeam/Water/internal/goremote"
	"github.com/SurTeam/Water/internal/goserver"
	"github.com/SurTeam/Water/internal/goservercmd"
	"github.com/SurTeam/Water/internal/goui"
	"github.com/SurTeam/Water/internal/goupdate"
)

type stringListFlag []string

func (values *stringListFlag) String() string {
	return strings.Join(*values, ",")
}

func (values *stringListFlag) Set(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return fmt.Errorf("SSH destination must not be empty")
	}
	*values = append(*values, value)
	return nil
}

// testUnfocusedStartup is set once at process start when WATER_TEST_UNFOCUSED=1.
var testUnfocusedStartup = os.Getenv("WATER_TEST_UNFOCUSED") == "1"

func isIsolatedTestLaunch() bool {
	return os.Getenv("WATER_TEST_INSTANCE") != "" || testUnfocusedStartup
}

func requestExistingGUINewWindow(socket string) error {
	client := goclient.New(socket)
	info, err := client.Inspect(300 * time.Millisecond)
	if err != nil || info.UISessions <= 0 {
		return errors.New("no running GUI session")
	}
	session, err := client.OpenSession()
	if err != nil {
		return err
	}
	defer func() { _ = session.Close() }()
	return session.CallTimeout("ui.menu", map[string]any{"action": "new-window"}, nil, 3*time.Second)
}

func launchDetachedGUI(arguments []string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	args := append([]string{"--foreground"}, arguments...)
	cmd := exec.Command(executable, args...)
	cmd.Env = os.Environ()
	detachCommand(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func Run(arguments []string, buildVariant string) error {
	var socket string
	var configPath string
	var foreground bool
	var sshDestinations stringListFlag
	flags := flag.NewFlagSet("water", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.StringVar(&socket, "socket", "", "Unix control socket (compatibility alias)")
	flags.StringVar(&socket, "control-socket", "", "Unix control socket")
	flags.StringVar(&configPath, "config", goconfig.ConfiguredLoadPath(buildVariant), "Water config JSON")
	flags.BoolVar(&foreground, "foreground", false, "run GUI in the foreground (used by app bundles and tests)")
	flags.Var(&sshDestinations, "ssh", "SSH destination to add to this window (may be repeated)")
	if err := flags.Parse(arguments); err != nil {
		return err
	}

	cfg, err := goconfig.Load(configPath)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	socket = resolveGUISocket(socket, cfg, buildVariant)

	// When invoked interactively from a terminal (not in isolated tests,
	// in-app update restarts, or --foreground mode), act as a one-shot
	// launcher: ask an already-running GUI to open a new window, or spawn a
	// detached GUI process so Ctrl-C in the terminal cannot kill Water.
	if !foreground && !isIsolatedTestLaunch() && !goupdate.PreserveServer() && shouldDetachFromTerminal() {
		if len(sshDestinations) == 0 {
			if err := requestExistingGUINewWindow(socket); err == nil {
				return nil
			}
		}
		return launchDetachedGUI(arguments)
	}

	return runWindowWithConnections(socket, configPath, cfg, buildVariant, sshDestinations)
}

func runWindow(socket, configPath string, cfg goconfig.AppConfig, buildVariant string) error {
	return runWindowWithConnections(socket, configPath, cfg, buildVariant, nil)
}

func runWindowWithConnection(socket, configPath string, cfg goconfig.AppConfig, buildVariant, remoteDestination string) error {
	var destinations []string
	if strings.TrimSpace(remoteDestination) != "" {
		destinations = []string{remoteDestination}
	}
	return runWindowWithConnections(socket, configPath, cfg, buildVariant, destinations)
}

func runWindowWithConnections(socket, configPath string, cfg goconfig.AppConfig, buildVariant string, sshDestinations []string) error {
	var w *goui.EbitengineWindow
	invalidate := func() {
		if w != nil {
			w.Invalidate()
		}
	}
	multi := goui.NewMultiWorkspaceClient(invalidate)
	w = goui.NewEbitengineWindow(multi, cfg)
	w.SetTestInstance(os.Getenv("WATER_TEST_INSTANCE"))
	restartArgs := []string{"--foreground", "--control-socket", socket, "--config", configPath}
	for _, destination := range sshDestinations {
		restartArgs = append(restartArgs, "--ssh", destination)
	}
	updates := goupdate.NewManager(gobuild.Version, buildVariant, restartArgs, invalidate)
	defer updates.Close()
	w.SetUpdateManager(updates)
	w.SetBeforeUpdateInstall(func() {
		if frame := w.CaptureWindowFrame(); frame != nil {
			_ = goclient.SaveWindowState(goclient.WindowStatePath(configPath, buildVariant), buildVariant, *frame, true)
		}
	})
	w.SetNewWindowHandler(func() error {
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		args := []string{"--foreground", "--control-socket", socket, "--config", configPath}
		for _, destination := range sshDestinations {
			args = append(args, "--ssh", destination)
		}
		command := exec.Command(executable, args...)
		command.Env = os.Environ()
		detachCommand(command)
		if err := command.Start(); err != nil {
			return err
		}
		go func() { _ = command.Wait() }()
		return nil
	})
	defer w.Close()
	settingsStore := goui.NewSettingsStore(cfg)
	operations := &serverOperations{configPath: configPath, variant: buildVariant, cfg: cfg, window: w, settings: settingsStore, multi: multi}
	multi.SetServerOperator(operations.operate)
	localEntry := goui.ConnectionEntry{ID: uuid.New(), Name: "Local", Kind: "local", Status: "connected", SocketPath: socket}

	localSession, _, localStarted, localErr := connectOrStartWithRecovery(socket, configPath, cfg, buildVariant, pendingRecovery(configPath, buildVariant, localEntry))
	if localErr == nil && !localStarted && !pendingRecovery(configPath, buildVariant, localEntry) && !isIsolatedTestLaunch() {
		if replacedSession, err := restartOutdatedLocalServer(localSession, localEntry, configPath, buildVariant); err == nil {
			localSession = replacedSession
		} else if replacedSession == nil {
			localErr = err
		}
	}
	w.SetUpdateRestartAllowed(true)
	if localErr == nil {
		w.SetQuitServerHandler(func() error {
			session := multi.ConnectionSession(localEntry.ID)
			if session == nil {
				return fmt.Errorf("local connection is unavailable")
			}
			return shutdownLocalServer(w, session)
		})
		localView := operations.newView(localSession, localEntry)
		closeLocal := operations.closeSession(localSession, nil)
		if err := multi.AddConnection(localEntry, localView, closeLocal, len(sshDestinations) == 0); err != nil {
			return err
		}
	} else if len(sshDestinations) == 0 {
		return localErr
	}

	// Register this after local connection setup so child sessions and terminal
	// attachments are closed before the GUI-owned session disconnects.
	defer multi.Close()

	makeRemote := func(rawDestination string, interactive bool) (goui.ConnectionEntry, *goui.WorkspaceClient, func(), error) {
		destination, err := goremote.ValidateDestination(rawDestination)
		if err != nil {
			return goui.ConnectionEntry{}, nil, nil, err
		}
		var tunnel *goremote.Tunnel
		if interactive {
			tunnel, err = goremote.ConnectInteractive(destination, multi.PromptSSH)
		} else {
			tunnel, err = goremote.Connect(destination)
		}
		if err != nil {
			return goui.ConnectionEntry{}, nil, nil, fmt.Errorf("connect remote Water server %s: %w", destination, err)
		}
		session, err := tunnel.Client().OpenSession()
		if err != nil {
			_ = tunnel.Close()
			if warnings := tunnel.Warnings(); warnings != "" {
				err = fmt.Errorf("%w\n\nSSH diagnostics:\n%s", err, warnings)
			}
			return goui.ConnectionEntry{}, nil, nil, fmt.Errorf("open remote Water session %s: %w", destination, err)
		}
		entry := goui.ConnectionEntry{
			ID:               uuid.New(),
			Name:             destination,
			Kind:             "remote",
			Status:           "connected",
			SocketPath:       tunnel.LocalSocket(),
			RemoteSocketPath: tunnel.RemoteSocket(),
			Destination:      destination,
		}
		view := operations.newView(session, entry)
		view.ShowSSHWarnings(tunnel.Warnings())
		// A remote server outlives this GUI, so an outdated one must be offered a
		// restart with the bundled build instead of being reused silently.
		if sidelined := tunnel.Sidelined(); sidelined != nil {
			// An incompatible server keeps its endpoint; this build runs beside it.
			view.ShowSidelinedServer(sidelined.Socket, sidelined.Version, gobuild.Version)
		} else {
			view.PromptServerRestartIfOutdated()
		}
		closeRemote := func() {
			_ = session.Close()
			_ = tunnel.Close()
		}
		return entry, view, closeRemote, nil
	}
	remoteFactory := func(destination string) (goui.ConnectionEntry, *goui.WorkspaceClient, func(), error) {
		return makeRemote(destination, false)
	}
	multi.SetRemoteConnector(remoteFactory)
	multi.SetInteractiveRemoteConnector(func(destination string) (goui.ConnectionEntry, *goui.WorkspaceClient, func(), error) {
		return makeRemote(destination, true)
	})

	for _, rawDestination := range sshDestinations {
		entry, view, closeRemote, err := remoteFactory(rawDestination)
		if err != nil {
			return fmt.Errorf("SSH destination %q: %w", rawDestination, err)
		}
		if err := multi.AddConnection(entry, view, closeRemote, true); err != nil {
			if closeRemote != nil {
				closeRemote()
			}
			return err
		}
	}
	if len(multi.ConnectionEntries()) == 0 {
		if localErr != nil {
			return localErr
		}
		return fmt.Errorf("no Water connection is available")
	}

	if err := multi.Bootstrap(); err != nil {
		return err
	}
	multi.Run()

	title := "Water"
	if os.Getenv("WATER_TEST_INSTANCE") != "" {
		title = "Water Test · " + os.Getenv("WATER_TEST_INSTANCE")
	}
	ebiten.SetWindowTitle(title)
	ebiten.SetWindowDecorated(false)
	initialSize, minimumSize := w.InitialWindowSize(), w.MinimumWindowSize()
	savedWindow, _ := goclient.ConsumePendingWindowState(goclient.WindowStatePath(configPath, buildVariant), buildVariant)
	if savedWindow == nil {
		savedWindow = goclient.LoadSavedWindowFromRecovery(operations.recoveryPath(localEntry), buildVariant, recoveryEndpoint(localEntry))
	}
	if savedWindow != nil {
		width := max(minimumSize.X, savedWindow.Width)
		height := max(minimumSize.Y, savedWindow.Height)
		ebiten.SetWindowSize(width, height)
		ebiten.SetWindowPosition(savedWindow.X, savedWindow.Y)
		// Re-apply size/position/maximized state on the first live frame so
		// macOS GLFW window creation does not override the pre-run position.
		w.QueueRestoreWindowFrame(savedWindow)
	} else {
		ebiten.SetWindowSize(initialSize.X, initialSize.Y)
	}
	ebiten.SetWindowSizeLimits(minimumSize.X, minimumSize.Y, -1, -1)
	ebiten.SetWindowResizingMode(ebiten.WindowResizingModeEnabled)
	ebiten.SetWindowClosingHandled(true)
	ebiten.SetRunnableOnUnfocused(true)
	// Hidden windows keep Update running to service control and terminal input.
	// Draw owns clearing so an invisible frame submits no graphics commands.
	ebiten.SetScreenClearedEveryFrame(false)
	// Retaining the screen alone still runs Update at 60 Hz. Minimum FPS mode
	// sleeps until native input or the window's bounded scheduler wakes it.
	ebiten.SetFPSMode(ebiten.FPSModeVsyncOffMinimum)
	// Update exactly once before each presentation, including minimum mode;
	// text events must not accumulate while fixed-tick catch-up skips an Update.
	ebiten.SetTPS(ebiten.SyncWithFPS)
	runOptions := &ebiten.RunGameOptions{ScreenTransparent: true, X11ClassName: "Water", X11InstanceName: "water-" + buildVariant}
	if testUnfocusedStartup {
		// The regression runner sets WATER_TEST_UNFOCUSED=1 so every GUI it
		// opens starts InitUnfocused: no test window steals the user's key
		// window. This is separate from WATER_TEST_INSTANCE (which only
		// names the window title and is also set by manual single-script
		// runs that keep the focused startup).
		//
		// Must be set on the RunGameOptions itself: when options is non-nil,
		// Ebitengine uses options.InitUnfocused, NOT the SetInitFocused
		// atomic (see toUIRunOptions in run.go).
		runOptions.InitUnfocused = true
	}
	runErr := ebiten.RunGameWithOptions(w, runOptions)
	if !isIsolatedTestLaunch() {
		if frame := w.CaptureWindowFrame(); frame != nil {
			_ = goclient.SaveWindowState(goclient.WindowStatePath(configPath, buildVariant), buildVariant, *frame, true)
		}
	}
	return runErr
}

func connectOrStart(socket, configPath string, cfg goconfig.AppConfig, buildVariant string) (*goclient.Session, *goserver.Server, bool, error) {
	return connectOrStartWithRecovery(socket, configPath, cfg, buildVariant, false)
}

func connectOrStartWithRecovery(socket, configPath string, cfg goconfig.AppConfig, buildVariant string, empty bool) (*goclient.Session, *goserver.Server, bool, error) {
	client := goclient.New(socket)
	if session, err := client.OpenSession(); err == nil {
		return session, nil, false, nil
	}
	probe, probeErr := net.DialTimeout("unix", socket, 250*time.Millisecond)
	if probeErr == nil {
		_ = probe.Close()
	}
	var timeoutErr net.Error
	if probeErr == nil || errors.As(probeErr, &timeoutErr) && timeoutErr.Timeout() {
		// A listener that accepts connections (or whose backlog is temporarily
		// full) may simply be slow to answer the first RPC. Retry the live
		// server instead of mistaking a transport timeout for incompatibility
		// or attempting to replace a socket it still owns.
		if session, retryErr := waitForSession(socket, 5*time.Second); retryErr == nil {
			return session, nil, false, nil
		} else {
			return nil, nil, false, fmt.Errorf("existing Water server at %s did not complete the GUI handshake (socket left untouched): %w", socket, retryErr)
		}
	}
	if !cfg.Server.AutoStart {
		return nil, nil, false, fmt.Errorf("server is not available at %s and auto_start is disabled", socket)
	}

	if err := startDetachedServerWithRecovery(socket, configPath, buildVariant, empty); err != nil {
		if session, connectErr := waitForSession(socket, 5*time.Second); connectErr == nil {
			return session, nil, false, nil
		}
		return nil, nil, false, err
	}
	session, err := waitForSession(socket, 5*time.Second)
	if err != nil {
		return nil, nil, false, err
	}
	return session, nil, true, nil
}

func waitForSession(socket string, timeout time.Duration) (*goclient.Session, error) {
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		session, err := goclient.New(socket).OpenSession()
		if err == nil {
			return session, nil
		}
		last = err
		time.Sleep(50 * time.Millisecond)
	}
	if last == nil {
		last = fmt.Errorf("timed out")
	}
	return nil, fmt.Errorf("server at %s did not become ready: %w", socket, last)
}

func startDetachedServer(socket, configPath, buildVariant string) error {
	return startDetachedServerWithRecovery(socket, configPath, buildVariant, false)
}

func startDetachedServerWithRecovery(socket, configPath, buildVariant string, empty bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	serverPath, serverPrefix, err := resolveServerCommand(exe, buildVariant)
	if err != nil {
		return err
	}

	args := append([]string{}, serverPrefix...)
	args = append(args, "--control-socket", socket, "--config", configPath, "--daemonize")
	if empty {
		args = append(args, "--empty-workspace")
	}
	cmd := exec.Command(serverPath, args...)
	// Older Water servers leaked their private daemon marker into PTY shells.
	// A GUI launched from one of those shells must still start a fresh launcher.
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "WATER_GO_DAEMON_CHILD=") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		message := strings.TrimSpace(string(out))
		if message == "" {
			message = err.Error()
		}
		return fmt.Errorf("could not start water-server: %s", message)
	}
	return nil
}

func matchesServerDescriptor(candidate string, prefixArgs []string, variant string) error {
	info, err := os.Stat(candidate)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("is a directory")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	args := append(append([]string{}, prefixArgs...), "--server-info")
	cmd := exec.CommandContext(ctx, candidate, args...)
	cmd.WaitDelay = 250 * time.Millisecond
	raw, err := cmd.Output()
	cancel()
	if err != nil {
		return fmt.Errorf("descriptor unavailable: %w", err)
	}
	var descriptor goprotocol.Descriptor
	if json.Unmarshal(raw, &descriptor) != nil || descriptor.BuildVariant != variant || descriptor.ProtocolVersion != goprotocol.ProtocolVersion || descriptor.APISignature != goprotocol.APISignature || descriptor.ServerRevision != gobuild.ServerRevision {
		return fmt.Errorf("variant, protocol or server revision differs")
	}
	return nil
}

func preflightLocalServerRestart(executable, variant string) error {
	_, _, err := resolveServerCommand(executable, variant)
	return err
}

func resolveServerCommand(executable, variant string) (string, []string, error) {
	selfErr := matchesServerDescriptor(executable, []string{goservercmd.ServerFlag}, variant)
	if selfErr == nil {
		return executable, []string{goservercmd.ServerFlag}, nil
	}
	sibling, err := resolveSiblingServer(executable, variant)
	if err != nil {
		return "", nil, fmt.Errorf("%s %s: %v; %w", executable, goservercmd.ServerFlag, selfErr, err)
	}
	return sibling, nil, nil
}

func resolveSiblingServer(executable, variant string) (string, error) {
	names := []string{"water-server"}
	if variant == "dev" {
		names = []string{"water-srv-dev", "water-server"}
	}
	var candidates []string
	for _, name := range names {
		candidates = append(candidates, filepath.Join(filepath.Dir(executable), goplatform.ExecutableName(name)))
	}
	// PATH fallback is variant-specific and must pass the same full descriptor check.
	pathName := "water-server"
	if variant == "dev" {
		pathName = "water-srv-dev"
	}
	if found, err := exec.LookPath(pathName); err == nil {
		candidates = append(candidates, found)
	}
	var failures []string
	seen := make(map[string]bool)
	for _, candidate := range candidates {
		if seen[candidate] {
			continue
		}
		seen[candidate] = true
		if err := matchesServerDescriptor(candidate, nil, variant); err != nil {
			failures = append(failures, candidate+": "+err.Error())
			continue
		}
		return candidate, nil
	}
	return "", fmt.Errorf("no matching server executable next to %s: %s", executable, strings.Join(failures, "; "))
}

func resolveGUISocket(explicit string, cfg goconfig.AppConfig, buildVariant string) string {
	if explicit != "" {
		return explicit
	}
	if p := os.Getenv("WATER_CONTROL_SOCKET"); p != "" {
		return p
	}
	if p := os.Getenv("WATER_SOCKET"); p != "" {
		return p
	}
	if cfg.Server.SocketPath != nil && strings.TrimSpace(*cfg.Server.SocketPath) != "" {
		return strings.TrimSpace(*cfg.Server.SocketPath)
	}
	if cfg.Startup.ControlSocket != nil && strings.TrimSpace(*cfg.Startup.ControlSocket) != "" {
		return strings.TrimSpace(*cfg.Startup.ControlSocket)
	}
	return goplatform.DefaultSocket(buildVariant)
}
