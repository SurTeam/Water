package godaemon

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/SurTeam/Water/internal/gosupervisor"
)

// RunSupervisor hosts the independent PTY owner until shutdown or a signal.
// Both the standalone local helper and merged headless server use this path.
func RunSupervisor(socket string) error {
	stopMemory := ConfigureMemory(true)
	defer stopMemory()

	supervisor := gosupervisor.NewServer()
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sig)
	if err := supervisor.Listen(socket); err != nil {
		return err
	}
	select {
	case <-sig:
	case <-supervisor.Done():
	}
	return supervisor.Close()
}
