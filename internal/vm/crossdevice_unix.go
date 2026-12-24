//go:build !windows

package vm

import (
	"errors"
	"syscall"
)

func crossesDevices(err error) bool { return errors.Is(err, syscall.EXDEV) }
