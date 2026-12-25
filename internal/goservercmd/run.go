package goservercmd

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/SurTeam/Water/internal/gobridge"
	"github.com/SurTeam/Water/internal/gobuild"
	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/goplatform"
	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/SurTeam/Water/internal/goserver"
	"github.com/SurTeam/Water/internal/gosupervisor"
)

// ServerFlag is the internal multi-call flag used when the main Water binary
// runs the local headless server role.
const ServerFlag = "--internal-server"

// Run executes the headless Water server or PTY supervisor CLI.
// When invoked via the multi-call main binary, internalServer must be true so
// --daemonize re-execs with ServerFlag preserved.
func Run(args []string, internalServer bool) {
	buildVariant := gobuild.Variant
	serverVersion := gobuild.Version

	var socket string
	var configPath string
	var noInitialTerminal bool
	var emptyWorkspace bool
	var daemonize bool
	var printVariant bool
	var printVersion bool
	var printServerInfo bool
	var ptySupervisor bool
	var stdioBridge, endpointStatus bool

	flags := flag.NewFlagSet("water-server", flag.ExitOnError)
	flags.StringVar(&socket, "socket", "", "Unix control socket (compatibility alias)")
	flags.StringVar(&socket, "control-socket", "", "Unix control socket")
	flags.StringVar(&configPath, "config", goconfig.ConfiguredLoadPath(buildVariant), "Water config JSON")
	flags.BoolVar(&noInitialTerminal, "no-initial-terminal", false, "create the initial workspace without a terminal")
	flags.BoolVar(&emptyWorkspace, "empty-workspace", false, "start without an initial workspace")
	flags.BoolVar(&emptyWorkspace, "no-initial-workspace", false, "start without an initial workspace")
	flags.BoolVar(&daemonize, "daemonize", false, "detach the server process")
	flags.BoolVar(&printVariant, "build-variant", false, "print build variant and exit")
	flags.BoolVar(&printVersion, "version", false, "print version and exit")
	flags.BoolVar(&printServerInfo, "server-info", false, "print server compatibility descriptor and exit")
	flags.BoolVar(&printVersion, "V", false, "print version and exit")
	flags.BoolVar(&ptySupervisor, "pty-supervisor", false, "own PTYs for a Water server (internal)")
	flags.BoolVar(&stdioBridge, "stdio-bridge", false, "relay an existing private socket over encoded SSH stdio (internal)")
	flags.BoolVar(&endpointStatus, "endpoint-status", false, "probe a private endpoint without replacing it (internal)")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "water-server [--control-socket PATH] [--config PATH] [--no-initial-terminal] [--empty-workspace] [--daemonize]")
		flags.PrintDefaults()
	}
	_ = flags.Parse(args)

	if stdioBridge || endpointStatus {
		if socket == "" {
			fmt.Fprintln(os.Stderr, "private socket path is required")
			os.Exit(2)
		}
		connection, err := net.DialTimeout("unix", socket, time.Second)
		if endpointStatus {
			if err == nil {
				connection.Close()
				fmt.Println("occupied")
				return
			}
			if errors.Is(err, os.ErrNotExist) || goplatform.ConnectionRefused(err) {
				fmt.Println("free")
				return
			}
		} else if err == nil {
			err = gobridge.Relay(connection, os.Stdin, os.Stdout)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "water-server bridge:", err)
			os.Exit(1)
		}
		return
	}
	if printServerInfo {
		_ = json.NewEncoder(os.Stdout).Encode(goprotocol.Descriptor{BuildVariant: buildVariant, Version: serverVersion, ServerRevision: gobuild.ServerRevision, ProtocolVersion: goprotocol.ProtocolVersion, APISignature: goprotocol.APISignature, Capabilities: goprotocol.ServerCapabilities()})
		return
	}
	if printVariant {
		fmt.Println(buildVariant)
		return
	}
	if printVersion {
		fmt.Printf("water-server %s\n", serverVersion)
		return
	}

	// The child has --daemonize removed. An inherited environment marker must
	// never turn a launcher into the long-lived server (and hang its caller).
	if daemonize {
		if err := startDetached(args, internalServer); err != nil {
			fmt.Fprintln(os.Stderr, "water-server:", err)
			os.Exit(1)
		}
		return
	}

	if ptySupervisor {
		stopMemory := configureDaemonMemory(true)
		defer stopMemory()
		// Internal role: hold PTYs so a restarted server can resume programs.
		supervisor := gosupervisor.NewServer()
		sig := make(chan os.Signal, 2)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		if err := supervisor.Listen(socket); err != nil {
			fmt.Fprintln(os.Stderr, "water-server: pty supervisor:", err)
			os.Exit(1)
		}
		select {
		case <-sig:
		case <-supervisor.Done():
		}
		_ = supervisor.Close()
		return
	}

	stopMemory := configureDaemonMemory(false)
	defer stopMemory()

	cfg, err := goconfig.Load(configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "water-server: config:", err)
		os.Exit(1)
	}
	socket = resolveSocket(socket, cfg, buildVariant)
	initialWorkspace := cfg.Startup.InitialWorkspace && !emptyWorkspace
	initialTerminal := cfg.Startup.InitialTerminal && !noInitialTerminal && initialWorkspace

	srv := goserver.NewWithConfig(socket, cfg)
	srv.ConfigPath = configPath
	// Own panes through a PTY supervisor so a later server instance can resume the
	// programs instead of restarting them. Failure to start it is reported but
	// must not prevent the server from serving terminals itself.
	if err := srv.EnableSupervisorFromEnv(); err != nil {
		fmt.Fprintln(os.Stderr, "water-server: pty supervisor unavailable, terminals run in-process:", err)
	}
	srv.Build = buildVariant
	srv.Version = serverVersion
	if err := srv.Initialize(initialWorkspace, initialTerminal); err != nil {
		fmt.Fprintln(os.Stderr, "water-server: initialize:", err)
		os.Exit(1)
	}

	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	signal.Ignore(syscall.SIGHUP)
	go func() { <-sig; _ = srv.Close() }()

	fmt.Fprintf(os.Stderr, "water-server(go): %s\n", socket)
	if err := srv.ListenAndServe(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func resolveSocket(explicit string, cfg goconfig.AppConfig, buildVariant string) string {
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

func startDetached(args []string, internalServer bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	childArgs := make([]string, 0, len(args)+1)
	if internalServer {
		childArgs = append(childArgs, ServerFlag)
	}
	for _, arg := range args {
		if arg == "--daemonize" {
			continue
		}
		childArgs = append(childArgs, arg)
	}
	cmd := exec.Command(exe, childArgs...)
	cmd.Env = make([]string, 0, len(os.Environ()))
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "WATER_GO_DAEMON_CHILD=") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	goplatform.Detach(cmd)
	return cmd.Start()
}
