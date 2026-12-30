package gouiapp

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/SurTeam/Water/internal/gobuild"
	"github.com/SurTeam/Water/internal/goclient"
	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/SurTeam/Water/internal/goplatform"
	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/SurTeam/Water/internal/goremote"
	"github.com/SurTeam/Water/internal/goui"
	"github.com/SurTeam/Water/internal/goupdate"
)

type serverOperations struct {
	configPath, variant string
	cfg                 goconfig.AppConfig
	window              *goui.EbitengineWindow
	settings            *goui.SettingsStore
	multi               *goui.MultiWorkspaceClient
}

func recoveryEndpoint(entry goui.ConnectionEntry) string {
	if entry.Kind == "remote" {
		return "ssh:" + entry.Destination
	}
	return "local:" + entry.SocketPath
}
func (o *serverOperations) recoveryPath(entry goui.ConnectionEntry) string {
	return goclient.RecoveryPath(o.configPath, o.variant, recoveryEndpoint(entry))
}
func (o *serverOperations) newView(s *goclient.Session, entry goui.ConnectionEntry) *goui.WorkspaceClient {
	if entry.Kind == "local" && s.Server.ServerPID > 0 {
		o.window.SetUpdateRestartAllowed(s.Server.ServerPID != os.Getpid())
	}
	c := goui.NewWorkspaceClientWithConnection(s, o.window.Invalidate, o.cfg, entry.Destination)
	o.window.Attach(c)
	c.SetConfigPath(o.configPath)
	c.SetSettingsStore(o.settings)
	path := o.recoveryPath(entry)
	if err := goclient.RestorePending(s, path, o.variant, recoveryEndpoint(entry)); err != nil {
		c.SetServerRecoveryError(path, err)
	}
	return c
}
func (o *serverOperations) operate(entry goui.ConnectionEntry, session *goclient.Session, action string) (goui.ConnectionEntry, *goui.WorkspaceClient, func(), string, error) {
	path := o.recoveryPath(entry)
	endpoint := recoveryEndpoint(entry)
	fail := func(err error) (goui.ConnectionEntry, *goui.WorkspaceClient, func(), string, error) {
		return entry, nil, nil, path, err
	}
	if o.window.Updating() || goupdate.PreserveServer() {
		return fail(errors.New("software update is in progress; server was left running"))
	}
	project := func(d *gomodel.RecoveryLayout) { o.multi.ProjectRecoveryLayout(entry.ID, d) }
	saveWindow := func() {
		if o.window == nil {
			return
		}
		if frame := o.window.CaptureWindowFrame(); frame != nil {
			_ = goclient.SaveWindowState(goclient.WindowStatePath(o.configPath, o.variant), o.variant, *frame, true)
		}
	}
	if action == "backup" {
		_, err := goclient.PrepareRecovery(session, path, o.variant, endpoint, false, project)
		if err == nil {
			saveWindow()
		}
		return fail(err)
	}
	if action != "restart" && action != "restore" {
		return fail(errors.New("unknown server operation"))
	}
	var restoreWindow *gomodel.RecoveryWindow
	if action == "restart" {
		if entry.Kind == "local" {
			executable, err := os.Executable()
			if err != nil {
				return fail(err)
			}
			if err := preflightLocalServerRestart(executable, o.variant); err != nil {
				return fail(fmt.Errorf("replacement preflight; server left running: %w", err))
			}
		}
		if !goprotocol.HasCapability(session.Server.Capabilities, "recovery/v1") {
			return fail(errors.New("legacy server cannot safely export current directories; automatic restart is unavailable"))
		}
		p, err := goclient.PrepareRecovery(session, path, o.variant, endpoint, true, project)
		if err != nil {
			return fail(err)
		}
		saveWindow()
		if o.window.Updating() || goupdate.PreserveServer() {
			_ = session.CallTimeout("recovery.cancel", map[string]any{"token": p.Token}, nil, time.Second)
			return fail(errors.New("software update is in progress; server was left running"))
		}
		if err := session.CallTimeout("recovery.shutdown", map[string]any{"token": p.Token}, nil, 3*time.Second); err != nil {
			_ = session.CallTimeout("recovery.cancel", map[string]any{"token": p.Token}, nil, time.Second)
			return fail(err)
		}
		if entry.Kind == "remote" {
			err = goremote.WaitForShutdown(entry.Destination, entry.RemoteSocketPath, 5*time.Second)
		} else {
			err = goclient.WaitForShutdown(goclient.New(entry.SocketPath), p.Layout.SourceInstance, 5*time.Second)
		}
		if err != nil {
			return fail(err)
		}
	} else {
		a, err := goclient.LoadRecovery(path, o.variant, endpoint)
		if err != nil {
			return fail(err)
		}
		if !a.Pending {
			return fail(errors.New("no pending recovery; saved backup remains available"))
		}
		restoreWindow = a.Layout.Window
		if info, err := goclient.New(entry.SocketPath).Inspect(time.Second); err == nil {
			if info.InstanceID == a.Layout.SourceInstance {
				return fail(errors.New("original server is still running; use Restart server to save and restart"))
			}
			var existingTunnel *goremote.Tunnel
			if entry.Kind == "remote" {
				existingTunnel, err = goremote.AttachExisting(entry.Destination, entry.RemoteSocketPath)
				if err != nil {
					return fail(err)
				}
				entry.SocketPath = existingTunnel.LocalSocket()
			}
			s, err := goclient.New(entry.SocketPath).OpenSession()
			if err != nil {
				if existingTunnel != nil {
					_ = existingTunnel.Close()
				}
				return fail(err)
			}
			if err := goclient.RestorePending(s, path, o.variant, endpoint); err != nil {
				_ = s.Close()
				if existingTunnel != nil {
					_ = existingTunnel.Close()
				}
				return fail(err)
			}
			if restoreWindow != nil && o.window != nil {
				o.window.QueueRestoreWindowFrame(restoreWindow)
			}
			view := o.newView(s, entry)
			return entry, view, o.closeSession(s, existingTunnel), path, nil
		}
	}
	var s *goclient.Session
	var tunnel *goremote.Tunnel
	var err error
	if entry.Kind == "remote" {
		tunnel, err = goremote.StartReplacement(entry.Destination, entry.RemoteSocketPath)
		if err == nil {
			entry.SocketPath = tunnel.LocalSocket()
			s, err = tunnel.Client().OpenSession()
		}
	} else {
		cfg, loadErr := goconfig.Load(o.configPath)
		if loadErr != nil {
			return fail(loadErr)
		}
		s, _, _, err = connectOrStartWithRecovery(entry.SocketPath, o.configPath, cfg, o.variant, true)
	}
	if err != nil {
		if tunnel != nil {
			_ = tunnel.Close()
		}
		return fail(fmt.Errorf("start replacement; recovery saved at %s: %w", path, err))
	}
	cleanup := o.closeSession(s, tunnel)
	if err := goclient.RestorePending(s, path, o.variant, endpoint); err != nil {
		_ = s.Close()
		if tunnel != nil {
			_ = tunnel.Close()
		}
		return fail(err)
	}
	if restoreWindow != nil && o.window != nil {
		o.window.QueueRestoreWindowFrame(restoreWindow)
	}
	return entry, o.newView(s, entry), cleanup, path, nil
}
func (o *serverOperations) closeSession(s *goclient.Session, tunnel *goremote.Tunnel) func() {
	// GUI sessions never own the shared server lifecycle. Legacy quit flags
	// must not terminate terminals when the last window disconnects.
	return func() {
		_ = s.Close()
		if tunnel != nil {
			_ = tunnel.Close()
		}
	}
}

func shutdownLocalServer(w *goui.EbitengineWindow, session *goclient.Session) error {
	if w.Updating() || goupdate.PreserveServer() {
		return errors.New("software update is in progress; server was left running")
	}
	const shutdownBudget = 5 * time.Second
	deadline := time.Now().Add(shutdownBudget)
	if err := session.CallTimeout("server.shutdown", map[string]any{}, nil, shutdownBudget); err != nil {
		return err
	}
	// server.shutdown replies before Server.Close() finishes stopping water-pty
	// and exiting water-server. Wait for both the session disconnect and the
	// local server process to exit so the GUI is the last Water.app process to
	// terminate (avoiding macOS Dock "Running in background" / exited-with-subordinates).
	if remaining := time.Until(deadline); remaining > 0 {
		timer := time.NewTimer(remaining)
		select {
		case <-session.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	if pid := session.Server.ServerPID; pid > 0 && pid != os.Getpid() {
		for localProcessAlive(pid) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
	}
	return nil
}

func localServerNeedsRestart(session *goclient.Session, executable string) bool {
	if session == nil || goupdate.PreserveServer() {
		return false
	}
	pid := session.Server.ServerPID
	if pid <= 0 || pid == os.Getpid() {
		return false
	}
	if !goprotocol.HasCapability(session.Server.Capabilities, "recovery/v1") {
		return false
	}
	if session.Server.ServerRevision != gobuild.ServerRevision {
		return true
	}
	replaced, err := goplatform.RunningBinaryReplaced(pid, executable)
	return err == nil && replaced
}

// restartOutdatedLocalServer restarts a reused local server when its binary
// was replaced on disk or its server revision differs from the newly launched
// GUI. The recovery shutdown preserves live PTY supervisor processes so the
// replacement server reattaches existing panes during RestorePending.
func restartOutdatedLocalServer(session *goclient.Session, entry goui.ConnectionEntry, configPath string, variant string) (*goclient.Session, error) {
	exe, err := os.Executable()
	if err != nil || !localServerNeedsRestart(session, exe) {
		return session, nil
	}
	if err := preflightLocalServerRestart(exe, variant); err != nil {
		return session, nil
	}
	path := goclient.RecoveryPath(configPath, variant, recoveryEndpoint(entry))
	endpoint := recoveryEndpoint(entry)
	p, err := goclient.PrepareRecovery(session, path, variant, endpoint, true)
	if err != nil {
		// For example, another GUI window is connected or an existing recovery
		// artifact is pending. Keep reusing the live server instead of blocking.
		return session, nil
	}
	if err := session.CallTimeout("recovery.shutdown", map[string]any{"token": p.Token}, nil, 3*time.Second); err != nil {
		_ = session.CallTimeout("recovery.cancel", map[string]any{"token": p.Token}, nil, time.Second)
		return session, nil
	}
	if err := goclient.WaitForShutdown(goclient.New(entry.SocketPath), p.Layout.SourceInstance, 5*time.Second); err != nil {
		return nil, err
	}
	_ = session.Close()
	freshCfg, err := goconfig.Load(configPath)
	if err != nil {
		return nil, fmt.Errorf("reload config after server shutdown; recovery saved at %s: %w", path, err)
	}
	newSession, _, _, err := connectOrStartWithRecovery(entry.SocketPath, configPath, freshCfg, variant, true)
	if err != nil {
		return nil, fmt.Errorf("start replacement; recovery saved at %s: %w", path, err)
	}
	return newSession, nil
}

func pendingRecovery(configPath, variant string, entry goui.ConnectionEntry) bool {
	a, err := goclient.LoadRecovery(goclient.RecoveryPath(configPath, variant, recoveryEndpoint(entry)), variant, recoveryEndpoint(entry))
	return err != nil && !errors.Is(err, os.ErrNotExist) || a.Pending
}
