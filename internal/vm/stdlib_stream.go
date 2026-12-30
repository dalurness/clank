package vm

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"time"
)

// ── Streaming I/O ──
// These return lazy iterators that yield lines one at a time,
// enabling memory-efficient processing of large files and streams.

// fs.stream-lines(path) -> Iterator[Str]
func (vm *VM) builtinFsStreamLines() error {
	path, err := vm.popStr()
	if err != nil {
		return err
	}
	f, openErr := os.Open(path)
	if openErr != nil {
		return vm.raiseOrTrap("E900", fmt.Sprintf("fs.stream-lines: %v", openErr))
	}
	scanner := bufio.NewScanner(f)
	done := false
	vm.push(vm.newIterWithCleanup(func(vm *VM) *Value {
		if done {
			return nil
		}
		if scanner.Scan() {
			v := ValStr(scanner.Text())
			return &v
		}
		done = true
		return nil
	}, func() {
		done = true
		f.Close()
	}))
	return nil
}

// lineReader returns a function that reads the next line, or nil at the end.
// Reading can block for good, so a task that is cancelled stops waiting for
// it and leaves the line to whoever reads next.
func lineReader(scanner *bufio.Scanner) func(vm *VM) *Value {
	var pending chan *Value
	return func(vm *VM) *Value {
		if pending == nil {
			ch := make(chan *Value, 1)
			pending = ch
			go func() {
				if !scanner.Scan() {
					ch <- nil
					return
				}
				v := ValStr(scanner.Text())
				ch <- &v
			}()
		}
		select {
		case v := <-pending:
			pending = nil
			return v
		case <-vm.ctx.Done():
			vm.iterErr = vm.trap("E011", "task cancelled")
			return nil
		}
	}
}

// http.stream-lines(url) -> Iterator[Str]
func (vm *VM) builtinHttpStreamLines() error {
	url, err := vm.popStr()
	if err != nil {
		return err
	}
	vm.limit.use()
	req, reqErr := http.NewRequestWithContext(vm.ctx, "GET", url, nil)
	if reqErr != nil {
		return vm.raiseOrTrap("E904", fmt.Sprintf("http.stream-lines: %v", reqErr))
	}
	timeoutMs := 30000
	root := vm.root()
	root.mu.Lock()
	if root.httpTimeout > 0 {
		timeoutMs = root.httpTimeout
	}
	root.mu.Unlock()
	client := &http.Client{Timeout: time.Duration(timeoutMs) * time.Millisecond}
	resp, doErr := client.Do(req)
	if doErr != nil {
		if errors.Is(doErr, context.Canceled) {
			return vm.trap("E011", "task cancelled")
		}
		return vm.raiseOrTrap("E904", fmt.Sprintf("http.stream-lines: %v", doErr))
	}
	next := lineReader(bufio.NewScanner(resp.Body))
	done := false
	vm.push(vm.newIterWithCleanup(func(vm *VM) *Value {
		if done {
			return nil
		}
		v := next(vm)
		done = v == nil && vm.iterErr == nil
		return v
	}, func() {
		done = true
		resp.Body.Close()
	}))
	return nil
}

// proc.stream(cmd) -> Iterator[Str]
// Runs a shell command and streams stdout lines as an iterator.
func (vm *VM) builtinProcStream() error {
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
	vm.limit.use()
	stdout, pipeErr := cmd.StdoutPipe()
	if pipeErr != nil {
		return vm.raiseOrTrap("E903", fmt.Sprintf("proc.stream: %v", pipeErr))
	}
	if startErr := cmd.Start(); startErr != nil {
		return vm.raiseOrTrap("E903", fmt.Sprintf("proc.stream: %v", startErr))
	}
	next := lineReader(bufio.NewScanner(stdout))
	done := false
	vm.push(vm.newIterWithCleanup(func(vm *VM) *Value {
		if done {
			return nil
		}
		v := next(vm)
		done = v == nil && vm.iterErr == nil
		return v
	}, func() {
		if !done {
			// short-circuited mid-stream: stop the process, don't wait for it
			done = true
			if cmd.Process != nil {
				cmd.Process.Kill()
			}
		}
		cmd.Wait()
	}))
	return nil
}

// io.stdin-lines() -> Iterator[Str]
// Reads lines from stdin as a lazy iterator.
func (vm *VM) builtinStdinLines() error {
	var reader io.Reader = os.Stdin
	if testStdin := vm.root().testStdin; testStdin != nil {
		reader = testStdin
	}
	next := lineReader(bufio.NewScanner(reader))
	done := false
	vm.push(vm.newIter(func(vm *VM) *Value {
		if done {
			return nil
		}
		v := next(vm)
		done = v == nil && vm.iterErr == nil
		return v
	}))
	return nil
}
