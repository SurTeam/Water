//go:build windows

package gouiapp

import "os/exec"

func detachCommand(cmd *exec.Cmd) {}

func shouldDetachFromTerminal() bool { return false }
