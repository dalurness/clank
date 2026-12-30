package vm

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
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
	next := lineReader(f)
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
		f.Close()
	}))
	return nil
}

// lineReader returns a function that reads the next line, or nil at the end.
// Reading can block for good, so a task that is cancelled stops waiting for
// it and leaves the line to whoever reads next.
func lineReader(source io.Reader) func(vm *VM) *Value {
	r := bufio.NewReaderSize(source, 64*1024)
	read := func() *Value {
		line, _ := r.ReadString('\n')
		if line == "" {
			return nil
		}
		v := ValStr(strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"))
		return &v
	}
	var pending chan *Value
	return func(vm *VM) *Value {
		if pending == nil {
			// A line that is here already needs no waiting.
			if buffered, _ := r.Peek(r.Buffered()); bytes.IndexByte(buffered, '\n') >= 0 {
				return read()
			}
			ch := make(chan *Value, 1)
			pending = ch
			go func() { ch <- read() }()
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
	next := lineReader(resp.Body)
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
	cmd := vm.shell(cmdStr)
	vm.limit.use()
	stdout, pipeErr := cmd.StdoutPipe()
	if pipeErr != nil {
		vm.forgetCommand(cmd)
		return vm.raiseOrTrap("E903", fmt.Sprintf("proc.stream: %v", pipeErr))
	}
	if startErr := cmd.Start(); startErr != nil {
		vm.forgetCommand(cmd)
		return vm.raiseOrTrap("E903", fmt.Sprintf("proc.stream: %v", startErr))
	}
	next := lineReader(stdout)
	done := false
	vm.push(vm.newIterWithCleanup(func(vm *VM) *Value {
		if done {
			return nil
		}
		v := next(vm)
		done = v == nil && vm.iterErr == nil
		if done {
			err := cmd.Wait()
			vm.forgetCommand(cmd)
			if vm.interrupted(err) {
				vm.iterErr = vm.trap("E011", "task cancelled")
			}
		}
		return v
	}, func() {
		if !done {
			// short-circuited mid-stream: stop the process, don't wait for it
			done = true
			if cmd.Process != nil {
				killTree(cmd.Process)
			}
		}
		cmd.Wait()
		vm.forgetCommand(cmd)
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
	next := lineReader(reader)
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
