//go:build !windows

package vm

import (
	"os"
	"syscall"
)

// echoSignal is sent by clank to itself, see settleSignals. Nothing else
// depends on it, and it comes after SIGINT and SIGTERM when several wait.
const echoSignal = syscall.SIGWINCH

func sendEcho() error { return syscall.Kill(os.Getpid(), echoSignal) }
