//go:build !windows

package gouiapp

import (
	"os"
	"os/exec"
	"syscall"
)

func detachCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0); err == nil {
		cmd.Stdin = devNull
		cmd.Stdout = devNull
		cmd.Stderr = devNull
	}
}

func isCharDevice(f *os.File) bool {
	if f == nil {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// shouldDetachFromTerminal returns true when water is invoked interactively
// from a shell/terminal rather than macOS LaunchServices (ppid == 1, non-TTY).
func shouldDetachFromTerminal() bool {
	if isCharDevice(os.Stdin) || isCharDevice(os.Stdout) || isCharDevice(os.Stderr) {
		return true
	}
	return os.Getppid() != 1
}
