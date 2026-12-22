//go:build !windows && !darwin

package goplatform

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

func ProcessStartTime(int) (time.Time, error) { return time.Time{}, errors.ErrUnsupported }

func RunningBinaryReplaced(int, string) (bool, error) { return false, nil }

func Detach(command *exec.Cmd) { command.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
