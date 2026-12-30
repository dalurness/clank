package vm

import (
	"sync"
	"time"
)

// RefCell is a mutable reference cell that tasks can share. A change that
// depends on the old value must not lose one another task makes meanwhile,
// so changes take turns. Reading never waits for a turn.
type RefCell struct {
	ID   int
	turn chan struct{} // holds an item while a change is under way
	// changer is the VM whose turn it is, nil if nobody's; see refTurns.
	changer *VM

	mu          sync.Mutex // guards the fields below
	val         Value
	handleCount int
	closed      bool
}

func newRefCell(id int, initial Value) *RefCell {
	return &RefCell{ID: id, turn: make(chan struct{}, 1), val: initial, handleCount: 1}
}

func (r *RefCell) read() Value {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.val
}

// addHandles changes the number of handles; without any, the cell is closed.
func (r *RefCell) addHandles(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handleCount += n
	r.closed = r.closed || r.handleCount <= 0
}

// refTurns guards who holds and who waits for a turn, over all refs, so that
// a circle of tasks waiting for each other can be seen.
var refTurns sync.Mutex

// changeRef replaces the value of a ref with what change makes of it, while
// no other task changes it, and returns the old value. If change fails the
// value stays. The change may use the same ref again: that is part of the
// same turn.
func (vm *VM) changeRef(r *RefCell, change func(old Value) (Value, error)) (Value, error) {
	refTurns.Lock()
	nested := r.changer == vm
	refTurns.Unlock()
	if !nested {
		if err := vm.takeTurn(r); err != nil {
			return Value{}, err
		}
		defer func() {
			refTurns.Lock()
			r.changer = nil
			refTurns.Unlock()
			<-r.turn
		}()
	}
	old := r.read()
	next, err := change(old)
	if err != nil {
		return Value{}, err
	}
	r.mu.Lock()
	r.val = next
	r.mu.Unlock()
	return old, nil
}

// cancelledTurnWait is how long a cancelled task still waits for its turn.
// Most changes take microseconds, and whether a task meets one is chance:
// that must not decide if its cleanup works. Only a long change is given up on.
const cancelledTurnWait = 500 * time.Millisecond

// takeTurn waits until this task may change r. Cancelling the task ends a
// long wait, except in shield.
func (vm *VM) takeTurn(r *RefCell) error {
	select {
	case r.turn <- struct{}{}:
		vm.setTurn(r)
		return nil
	default:
	}

	refTurns.Lock()
	for held := r; held != nil && held.changer != nil; held = held.changer.waitsFor {
		if held.changer == vm {
			refTurns.Unlock()
			return vm.trap("E027", "tasks wait for each other: each is inside a ref-modify and changes a ref that another one is modifying; change the refs in the same order everywhere, or keep the values in one ref")
		}
	}
	vm.waitsFor = r
	refTurns.Unlock()

	cancelled := vm.ctx.Done()
	if vm.shielded() {
		cancelled = nil
	}
	var giveUp <-chan time.Time
	for {
		select {
		case r.turn <- struct{}{}:
			vm.setTurn(r)
			return nil
		case <-cancelled:
			cancelled = nil
			if vm.limit.outOfTime() {
				return vm.endWait()
			}
			giveUp = time.After(cancelledTurnWait)
		case <-giveUp:
			return vm.endWait()
		}
	}
}

// endWait stops waiting for a turn because the task is cancelled.
func (vm *VM) endWait() error {
	refTurns.Lock()
	vm.waitsFor = nil
	refTurns.Unlock()
	return vm.trap("E011", "task cancelled")
}

// setTurn records that this task has the turn of r and waits for nothing.
func (vm *VM) setTurn(r *RefCell) {
	refTurns.Lock()
	r.changer = vm
	vm.waitsFor = nil
	refTurns.Unlock()
}

func (vm *VM) shielded() bool {
	root := vm.root()
	root.mu.Lock()
	defer root.mu.Unlock()
	t, ok := root.tasks[vm.currentTaskID]
	return ok && t.shieldDepth > 0
}

// popRef pops the ref an operation works on.
func (vm *VM) popRef(op string) (*RefCell, error) {
	v, _ := vm.pop()
	if v.Tag != TagHEAP || v.Heap.Kind != KindRef {
		return nil, vm.trap("E002", op+": expected Ref")
	}
	return v.Heap.Ref, nil
}

func (vm *VM) refWrite() error {
	next, _ := vm.pop()
	ref, err := vm.popRef("ref-write")
	if err != nil {
		return err
	}
	if _, err := vm.changeRef(ref, func(Value) (Value, error) { return next, nil }); err != nil {
		return err
	}
	vm.push(ValUnit())
	return nil
}

func (vm *VM) refSwap() error {
	next, _ := vm.pop()
	ref, err := vm.popRef("ref-swap")
	if err != nil {
		return err
	}
	old, err := vm.changeRef(ref, func(Value) (Value, error) { return next, nil })
	if err != nil {
		return err
	}
	vm.push(old)
	return nil
}

func (vm *VM) refCas() error {
	next, _ := vm.pop()
	expected, _ := vm.pop()
	ref, err := vm.popRef("ref-cas")
	if err != nil {
		return err
	}
	swapped := false
	old, err := vm.changeRef(ref, func(old Value) (Value, error) {
		if swapped = ValuesEqual(old, expected); swapped {
			return next, nil
		}
		return old, nil
	})
	if err != nil {
		return err
	}
	vm.push(ValTuple([]Value{ValBool(swapped), old}))
	return nil
}

func (vm *VM) refModify() error {
	fn, _ := vm.pop()
	ref, err := vm.popRef("ref-modify")
	if err != nil {
		return err
	}
	var next Value
	_, err = vm.changeRef(ref, func(old Value) (v Value, err error) {
		next, err = vm.callBuiltinFn(fn, []Value{old})
		return next, err
	})
	if err != nil {
		return err
	}
	vm.push(next)
	return nil
}
