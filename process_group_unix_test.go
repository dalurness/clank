//go:build !windows

package clank_test

import (
	"os/exec"
	"syscall"
)

// ownGroup and interruptGroup do to a program what a terminal does on Ctrl-C.
func ownGroup(cmd *exec.Cmd)       { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
func interruptGroup(cmd *exec.Cmd) { syscall.Kill(-cmd.Process.Pid, syscall.SIGINT) }
