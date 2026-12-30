package vm

import (
	"context"
	"math"
	"sync/atomic"
	"time"
)

// timeLimit is the limit of one with-timeout call. The tasks started inside
// it share it. A VM whose limit has expired stops at its next instruction,
// whatever it is doing, and no handler can catch that.
type timeLimit struct {
	outer   *timeLimit // the limit this one was set inside, if any
	expired atomic.Bool
	// inUse: a task or stream started inside may outlive the call, so its
	// context has to stay alive.
	inUse atomic.Bool
}

// outOfTime reports whether this limit or one around it has expired.
func (l *timeLimit) outOfTime() bool {
	for ; l != nil; l = l.outer {
		if l.expired.Load() {
			return true
		}
	}
	return false
}

// outlives notes that something bound to this VM's context may go on after
// the with-timeout call it was started in.
func (vm *VM) outlives() {
	for l := vm.limit; l != nil; l = l.outer {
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
	limit := &timeLimit{outer: outer}
	timer := time.AfterFunc(time.Duration(min(ms, math.MaxInt64/int(time.Millisecond)))*time.Millisecond, func() {
		limit.expired.Store(true)
		cancel()
	})
	undo := vm.markStacks()
	vm.ctx, vm.limit = ctx, limit
	defer func() {
		vm.ctx, vm.limit = outerCtx, outer
		if timer.Stop() && !limit.inUse.Load() {
			cancel()
		}
	}()

	result, err := vm.callBuiltinFn(fn, nil)
	if err == errTransfer || vm.halted || vm.root().exit.Load() != nil {
		return result, err
	}
	if err != nil && err == vm.shieldErr {
		return result, err // failed on its own, not for lack of time
	}
	if outer.outOfTime() {
		return result, vm.trap("E011", "task cancelled")
	}
	if limit.expired.Load() {
		undo()
		return vm.none()
	}
	if err != nil {
		return result, err
	}
	return vm.some(result)
}

// runCommand waits for run, which runs a command made with ctx. Cancelling
// ctx kills the command, but programs it started may keep its output open:
// those are not waited for.
func runCommand(ctx context.Context, run func() error) error {
	done := make(chan error, 1)
	go func() { done <- run() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	select {
	case <-done:
	case <-time.After(100 * time.Millisecond):
	}
	return context.Canceled
}
