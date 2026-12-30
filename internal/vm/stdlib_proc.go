package vm

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// ── Process execution (proc.*) ──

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
	cmd := exec.CommandContext(vm.ctx, cmdName, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := runCommand(vm.ctx, cmd.Run)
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
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(vm.ctx, "cmd", "/C", cmdStr)
	} else {
		cmd = exec.CommandContext(vm.ctx, "sh", "-c", cmdStr)
	}
	output := make(chan []byte, 1)
	runErr := runCommand(vm.ctx, func() error {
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
	root := vm.root()
	ex := &ExitError{Code: v.IntVal}
	if root.exit.CompareAndSwap(nil, ex) {
		root.cancel()
		close(root.exitCh)
	}
	return root.exit.Load()
}
