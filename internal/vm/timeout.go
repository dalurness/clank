package vm

import (
	"context"
	"errors"
	"math"
	"os/exec"
	"sync/atomic"
	"syscall"
	"time"
)

// timeLimit is the limit of one with-timeout call. The tasks started inside
// it share it. A VM whose limit has expired stops at its next instruction,
// whatever it is doing, and no handler can catch that.
//
// A shield body has a limit of its own that never expires. When the body is
// done, that limit is put inside the one the shield held off, so tasks the
// body started are subject to it from then on.
type timeLimit struct {
	outer atomic.Pointer[timeLimit] // the limit this one is inside, if any
	state atomic.Int32
	// inUse: a task or stream started inside may outlive the call, so its
	// context has to stay alive.
	inUse atomic.Bool
}

// The states of a timeLimit. Only a running one changes.
const (
	limitRunning = iota
	limitExpired
	limitMet
)

// end moves a running limit to state and reports whether it was running.
func (l *timeLimit) end(state int32) bool {
	return l.state.CompareAndSwap(limitRunning, state)
}

// outOfTime reports whether this limit or one around it has expired.
func (l *timeLimit) outOfTime() bool {
	for ; l != nil; l = l.outer.Load() {
		if l.state.Load() == limitExpired {
			return true
		}
	}
	return false
}

// use notes that something bound to the context of this limit may go on
// after the call it was started in.
func (l *timeLimit) use() {
	for ; l != nil; l = l.outer.Load() {
		l.inUse.Store(true)
	}
}

// withTimeout runs fn for at most ms milliseconds: Some(result), or None.
func (vm *VM) withTimeout(ms int, fn Value) (Value, error) {
	if ms <= 0 {
		return vm.none()
	}
	outerCtx, outer := vm.ctx, vm.limit
	ctx, cancel := context.WithCancel(outerCtx)
	limit := &timeLimit{}
	limit.outer.Store(outer)
	timer := time.AfterFunc(time.Duration(min(ms, math.MaxInt64/int(time.Millisecond)))*time.Millisecond, func() {
		if limit.end(limitExpired) {
			cancel()
		}
	})
	undo := vm.markStacks()
	vm.ctx, vm.limit = ctx, limit
	result, err := vm.callBuiltinFn(fn, nil)
	vm.ctx, vm.limit = outerCtx, outer
	timer.Stop()
	inTime := limit.end(limitMet)
	if inTime && !limit.inUse.Load() {
		cancel()
	}

	switch {
	case err == errTransfer || vm.halted || vm.root().exit.Load() != nil:
		return result, err
	case err != nil && err == vm.shieldErr:
		return result, err // failed on its own, not for lack of time
	case outer.outOfTime():
		return result, vm.trap("E011", "task cancelled")
	case !inTime:
		undo()
		return vm.none()
	case err != nil:
		return result, err
	}
	return vm.some(result)
}

// markStacks returns a function that puts the stacks back to where they are
// now, for a builtin whose callback was cut off.
func (vm *VM) markStacks() func() {
	data, calls, handlers, groups := len(vm.dataStack), len(vm.callStack), len(vm.handlerStack), len(vm.activeGroups)
	word, ip := vm.currentWord, vm.ip
	return func() {
		vm.dataStack = vm.dataStack[:data]
		vm.callStack = vm.callStack[:calls]
		vm.handlerStack = vm.handlerStack[:handlers]
		vm.activeGroups = vm.activeGroups[:groups]
		vm.currentWord, vm.ip = word, ip
	}
}

// callShielded runs fn so that neither cancelling this task nor a time limit
// around it interrupts fn or the tasks it starts, until fn is done.
func (vm *VM) callShielded(fn Value) (Value, error) {
	outerCtx, outer := vm.ctx, vm.limit
	ctx, cancel := context.WithCancel(context.WithoutCancel(outerCtx))
	limit := &timeLimit{}
	vm.ctx, vm.limit = ctx, limit
	result, err := vm.callBuiltinFn(fn, nil)
	vm.ctx, vm.limit = outerCtx, outer
	limit.outer.Store(outer)
	if limit.inUse.Load() {
		outer.use()
		context.AfterFunc(outerCtx, cancel)
	} else {
		cancel()
	}
	if err != nil && err != errTransfer {
		vm.shieldErr = err
	}
	return result, err
}

// stoppedBy reports whether a task that ended with err was told to stop, so
// that its failure is not news.
func (vm *VM) stoppedBy(err error) bool {
	return err != vm.shieldErr && (vm.ctx.Err() != nil || vm.limit.outOfTime())
}

// lockIterator waits until no other task is pulling from iter.
func (vm *VM) lockIterator(iter *IteratorState) error {
	if iter.mu.TryLock() {
		return nil
	}
	locked := make(chan struct{})
	ctx := vm.ctx
	go func() {
		iter.mu.Lock()
		select {
		case locked <- struct{}{}:
		case <-ctx.Done():
			iter.mu.Unlock()
		}
	}()
	select {
	case <-locked:
		return nil
	case <-ctx.Done():
		return vm.trap("E011", "task cancelled")
	}
}

// interrupted reports whether the task was told to stop by the time a program
// ended with err. Ctrl-C reaches the program and clank at the same moment, and the
// script must not go on because the program's end was noticed first.
func (vm *VM) interrupted(err error) bool {
	root := vm.root()
	root.settleSignals()
	if grace := signalGrace(err); root.echo != nil && grace > 0 {
		// On a busy machine clank's own signal can still be on its way.
		select {
		case <-vm.ctx.Done():
		case <-root.exitCh:
		case <-time.After(grace):
		}
	}
	return vm.ctx.Err() != nil || root.exit.Load() != nil
}

// signalGrace is how long to wait for a signal to clank after a program ended
// with err: long if it was SIGINT that ended it, or a program that a shell ran
// for it, as that comes from Ctrl-C.
func signalGrace(err error) time.Duration {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return 0
	}
	code := exit.ExitCode()
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		code = 128 + int(status.Signal())
	}
	switch code {
	case 128 + int(syscall.SIGINT):
		return 2 * time.Second
	case 128 + int(syscall.SIGTERM):
		return 200 * time.Millisecond
	}
	return 0
}

// settleSignals returns once the signals sent to clank so far have had their
// effect: it sends itself another one and waits for that to come through.
// Twice, as two that wait together may change places.
func (vm *VM) settleSignals() {
	if vm.echo == nil {
		return // the signals aren't handled
	}
	vm.echoMu.Lock()
	defer vm.echoMu.Unlock()
	for range 2 {
		select {
		case <-vm.echo: // left over
		default:
		}
		if sendEcho() != nil {
			return
		}
		select {
		case <-vm.echo:
		case <-vm.exitCh:
			return
		case <-time.After(100 * time.Millisecond):
			return
		}
	}
}

// runCommand waits for run, which runs a command made by vm.command. When
// the task is cancelled the command is killed; a daemon it started may still
// keep its output open, which is not waited for.
func (vm *VM) runCommand(cmd *exec.Cmd, run func() error) error {
	ctx := vm.ctx
	done := make(chan error, 1)
	go func() {
		err := run()
		vm.forgetCommand(cmd)
		done <- err
	}()
	select {
	case err := <-done:
		if vm.interrupted(err) {
			return context.Canceled
		}
		return err
	case <-ctx.Done():
	}
	select {
	case <-done:
	case <-time.After(100 * time.Millisecond):
	}
	return context.Canceled
}
