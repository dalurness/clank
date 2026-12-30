package vm

import (
	"syscall"
	"time"
)

// Windows has no signal to send to oneself: Ctrl-C gets a moment to arrive.
const echoSignal = syscall.Signal(-1)

func sendEcho() error {
	time.Sleep(2 * time.Millisecond)
	return syscall.EWINDOWS
}
