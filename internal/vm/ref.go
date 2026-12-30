package vm

import "sync"

// RefCell is a mutable reference cell that tasks can share. A change that
// depends on the old value must not lose one another task makes meanwhile,
// so changes take turns. Reading never waits for a turn.
type RefCell struct {
	ID   int
	turn chan struct{} // holds an item while a change is under way

	mu          sync.Mutex // guards the fields below
	val         Value
	changer     *VM // whose turn it is; nil if nobody's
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

func (r *RefCell) isChanger(vm *VM) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.changer == vm
}

// changeRef replaces the value of a ref with what change makes of it, while
// no other task changes it, and returns the old value. If change fails the
// value stays. The change may use the same ref again: that is part of the
// same turn.
func (vm *VM) changeRef(r *RefCell, change func(old Value) (Value, error)) (Value, error) {
	if !r.isChanger(vm) {
		select {
		case r.turn <- struct{}{}:
		case <-vm.ctx.Done():
			return Value{}, vm.trap("E011", "task cancelled")
		}
		r.setChanger(vm)
		defer func() {
			r.setChanger(nil)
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

func (r *RefCell) setChanger(vm *VM) {
	r.mu.Lock()
	r.changer = vm
	r.mu.Unlock()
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
