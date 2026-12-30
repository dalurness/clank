package vm

import (
	"os"
	"os/exec"
	"strconv"
)

// killTree kills a program and the programs it started.
func killTree(p *os.Process) error {
	exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(p.Pid)).Run()
	return p.Kill()
}
