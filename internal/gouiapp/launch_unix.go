//go:build !windows

package gouiapp

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/term"
)

func detachCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0); err == nil {
		cmd.Stdin = devNull
		cmd.Stdout = devNull
		cmd.Stderr = devNull
	}
}

func isTerminalFile(f *os.File) bool {
	if f == nil {
		return false
	}
	return term.IsTerminal(int(f.Fd()))
}

// shouldDetachFromTerminal returns true only when water is invoked directly
// from an interactive terminal (real TTY on stdin/stdout/stderr, not /dev/null
// or pipes), so macOS LaunchServices, `open -a`, and in-app updates never
// double-spawn a detached child process.
func shouldDetachFromTerminal() bool {
	return isTerminalFile(os.Stdin) || isTerminalFile(os.Stdout) || isTerminalFile(os.Stderr)
}
