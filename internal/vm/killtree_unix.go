//go:build !windows

package vm

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// killTree kills a program and the programs it started. They are not put in
// a process group of their own: that would take the terminal and Ctrl-C away
// from them. Each is paused before looking for its children, so that none
// can start another one meanwhile.
func killTree(p *os.Process) error {
	found := map[int]bool{p.Pid: true}
	if err := p.Signal(syscall.SIGSTOP); err != nil {
		return err // it has ended
	}
	for grew := true; grew; {
		grew = false
		for child, parent := range parentPids() {
			if found[parent] && !found[child] {
				found[child], grew = true, true
				syscall.Kill(child, syscall.SIGSTOP)
			}
		}
	}
	for pid := range found {
		if pid != p.Pid {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	return p.Kill()
}

// parentPids maps every process to its parent.
func parentPids() map[int]int {
	parents := map[int]int{}
	if stats, _ := filepath.Glob("/proc/[0-9]*/stat"); len(stats) > 0 {
		for _, path := range stats {
			// "pid (name) state parent ...", where the name can hold anything.
			data, _ := os.ReadFile(path)
			_, rest, ok := strings.Cut(string(data[strings.LastIndexByte(string(data), ')')+1:]), " ")
			if fields := strings.Fields(rest); ok && len(fields) > 1 {
				pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(path)))
				parents[pid], _ = strconv.Atoi(fields[1])
			}
		}
		return parents
	}
	out, _ := exec.Command("ps", "-A", "-o", "pid=,ppid=").Output()
	for _, line := range strings.Split(string(out), "\n") {
		if fields := strings.Fields(line); len(fields) == 2 {
			pid, _ := strconv.Atoi(fields[0])
			parents[pid], _ = strconv.Atoi(fields[1])
		}
	}
	return parents
}
