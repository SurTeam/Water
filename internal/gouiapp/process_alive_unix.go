//go:build unix

package gouiapp

import (
	"errors"
	"syscall"
)

func localProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
