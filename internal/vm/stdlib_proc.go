package vm

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// ── Process execution (proc.*) ──

// runningProgram is stopped by its cancel function.
type runningProgram struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// command prepares a program that is killed, with those it started, when this
// task is cancelled.
func (vm *VM) command(name string, args ...string) *exec.Cmd {
	ctx, cancel := context.WithCancel(vm.ctx)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Cancel = func() error {
		defer vm.forgetCommand(cmd)
		return killTree(cmd.Process)
	}
	root := vm.root()
	root.mu.Lock()
	defer root.mu.Unlock()
	if root.programs == nil {
		root.programs = map[*exec.Cmd]runningProgram{}
	}
	root.programs[cmd] = runningProgram{ctx, cancel}
	return cmd
}

// forgetCommand notes that a program made by command has ended.
func (vm *VM) forgetCommand(cmd *exec.Cmd) {
	root := vm.root()
	root.mu.Lock()
	if program, ok := root.programs[cmd]; ok && program.ctx.Err() == nil {
		defer program.cancel() // it has ended; this frees the context
	}
	delete(root.programs, cmd)
	root.mu.Unlock()
}

// awaitKills waits, for two seconds at most, until the programs that were told
// to stop are killed: all of them when the script exits early, even those in a
// shield. It is called before clank itself ends.
func (vm *VM) awaitKills() {
	for wait := 0; wait < 200; wait++ {
		vm.mu.Lock()
		stopping := false
		for _, program := range vm.programs {
			if vm.exit.Load() != nil {
				program.cancel()
			}
			stopping = stopping || program.ctx.Err() != nil
		}
		vm.mu.Unlock()
		if !stopping {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (vm *VM) shell(line string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return vm.command("cmd", "/C", line)
	}
	return vm.command("sh", "-c", line)
}

func (vm *VM) builtinProcRun() error {
	argList, err := vm.popList()
	if err != nil {
		return err
	}
	cmdName, err := vm.popStr()
	if err != nil {
		return err
	}
	args := make([]string, len(argList))
	for i, a := range argList {
		args[i] = ValueToString(a)
	}
	cmd := vm.command(cmdName, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := vm.runCommand(cmd, cmd.Run)
	exitCode := 0
	if runErr != nil {
		if errors.Is(runErr, context.Canceled) {
			return vm.trap("E011", "task cancelled")
		}
		if exitErr, ok := runErr.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return vm.raiseOrTrap("E903", fmt.Sprintf("proc.run: %v", runErr))
		}
	}
	fields := map[string]Value{
		"stdout": ValStr(stdout.String()),
		"stderr": ValStr(stderr.String()),
		"code":   ValInt(exitCode),
	}
	vm.push(ValRecord(fields, []string{"stdout", "stderr", "code"}))
	return nil
}

func (vm *VM) builtinProcSh() error {
	cmdStr, err := vm.popStr()
	if err != nil {
		return err
	}
	cmd := vm.shell(cmdStr)
	output := make(chan []byte, 1)
	runErr := vm.runCommand(cmd, func() error {
		out, err := cmd.Output()
		output <- out
		return err
	})
	if runErr != nil {
		if errors.Is(runErr, context.Canceled) {
			return vm.trap("E011", "task cancelled")
		}
		if exitErr, ok := runErr.(*exec.ExitError); ok {
			return vm.raiseOrTrap("E903", fmt.Sprintf("proc.sh: command failed (exit %d): %s", exitErr.ExitCode(), string(exitErr.Stderr)))
		}
		return vm.raiseOrTrap("E903", fmt.Sprintf("proc.sh: %v", runErr))
	}
	vm.push(ValStr(string(<-output)))
	return nil
}

// builtinProcExit ends the program from any task. The CLI prints the buffered
// stdout and passes the code to the OS.
func (vm *VM) builtinProcExit() error {
	v, err := vm.pop()
	if err != nil {
		return err
	}
	if v.Tag != TagINT {
		return vm.trap("E002", fmt.Sprintf("proc.exit: expected Int, got %s", tagName(v)))
	}
	vm.Exit(v.IntVal)
	return vm.root().exit.Load()
}

// Exit ends the program from any goroutine, as proc.exit does.
func (vm *VM) Exit(code int) {
	root := vm.root()
	if root.exit.CompareAndSwap(nil, &ExitError{Code: code}) {
		root.cancel()
		close(root.exitCh)
	}
}
