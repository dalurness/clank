package vm

import (
	"errors"
	"syscall"
)

const errorNotSameDevice = syscall.Errno(17)

func crossesDevices(err error) bool { return errors.Is(err, errorNotSameDevice) }
