package vm

import (
	"fmt"
	"sync/atomic"

	"github.com/dalurness/clank/internal/compiler"
)

// ── Loops ──
//
// `for`, map, filter, fold and flat-map keep their progress in a call frame
// instead of a Go loop. An effect performed in the body can then leave the
// loop and be resumed later like any other call.

// Word IDs of the looping builtins.
const (
	loopMap       = 1
	loopFilter    = 2
	loopFold      = 3
	loopFlatMap   = 4
	loopForEach   = 113
	loopForFilter = 114
	loopForFold   = 115
)

var loopNames = map[int]string{
	loopMap: "map", loopFilter: "filter", loopFold: "fold", loopFlatMap: "flat-map",
	loopForEach: "for", loopForFilter: "for", loopForFold: "for",
}

func isLoop(wordID int) bool {
	switch wordID {
	case loopMap, loopFilter, loopFold, loopFlatMap, loopForEach, loopForFilter, loopForFold:
		return true
	}
	return false
}

// stepLoop is the builtin loopWord calls before the first element and
// whenever the body has returned.
const stepLoop = 116

const loopWordID = -2

var loopWord = &compiler.BytecodeWord{
	Name: "(loop)", WordID: loopWordID, NumParams: -1,
	Code: []byte{compiler.OpCALL, 0, stepLoop},
}

// loopState is copied when a continuation is resumed, so nothing it refers
// to may change in place, except the iterator, which can't be rewound.
type loopState struct {
	kind    int
	fn      Value
	items   []Value
	next    int    // index in items
	iter    *Value // instead of items
	current Value  // element the body is running for
	running bool   // the body's result is on the stack
	acc     Value
	results results
}

// results is a list thatgrows in place while only one loop state extends
// it, and is copied when a second one does. Several tasks may resume the
// same continuation, so claiming the next slot is atomic.
type results struct {
	shared *resultBuffer
	n      int
}

type resultBuffer struct {
	used  atomic.Int64
	items []Value
}

func (r *results) add(v Value) {
	if r.shared == nil || r.n == len(r.shared.items) || !r.shared.used.CompareAndSwap(int64(r.n), int64(r.n+1)) {
		buffer := &resultBuffer{items: make([]Value, max(4, 2*r.n))}
		copy(buffer.items, r.items())
		buffer.used.Store(int64(r.n + 1))
		r.shared = buffer
	}
	r.shared.items[r.n] = v
	r.n++
}

func (r *results) items() []Value {
	if r.shared == nil {
		return nil
	}
	return r.shared.items[:r.n:r.n]
}

// callLoop starts a looping builtin with its arguments on the stack.
func (vm *VM) callLoop(kind int, tail bool) error {
	loop := &loopState{kind: kind}
	loop.fn, _ = vm.pop()
	if kind == loopFold || kind == loopForFold {
		loop.acc, _ = vm.pop()
	}
	collection, _ := vm.pop()
	if collection.Tag == TagHEAP && collection.Heap.Kind == KindReceiver && kind != loopFlatMap {
		collection = vm.receiverToIter(collection)
	}
	switch {
	case collection.Tag == TagHEAP && collection.Heap.Kind == KindList:
		loop.items = collection.Heap.Items
	case collection.Tag == TagHEAP && collection.Heap.Kind == KindDict && kind >= loopForEach:
		loop.items = collection.Heap.Dict.pairs()
	case kind == loopFlatMap:
		return vm.trap("E002", fmt.Sprintf("expected List, got %s", tagName(collection)))
	case collection.Tag == TagHEAP && collection.Heap.Kind == KindIterator:
		if collection.Heap.Iter.Closed && kind != loopForEach {
			return vm.trap("E017", loopNames[kind]+": iterator is closed")
		}
		loop.iter = &collection
	default:
		return vm.trap("E002", fmt.Sprintf("expected List, Dict or Iterator, got %s", tagName(collection)))
	}
	call := vm.doCall
	if tail {
		call = vm.doTailCall
	}
	if err := call(loopWordID); err != nil {
		return err
	}
	vm.currentFrame().Loop = loop
	return nil
}

// builtinStepLoop takes the body's result, if it has run, and calls it for
// the next element. After the last one it returns the loop's value.
func (vm *VM) builtinStepLoop() error {
	loop := vm.currentFrame().Loop
	if loop.running {
		result, err := vm.pop()
		if err != nil {
			return err
		}
		switch loop.kind {
		case loopMap, loopForEach:
			loop.results.add(result)
		case loopFilter, loopForFilter:
			if result.Tag == TagBOOL && result.BoolVal {
				loop.results.add(loop.current)
			}
		case loopFold, loopForFold:
			loop.acc = result
		case loopFlatMap:
			if result.Tag != TagHEAP || result.Heap.Kind != KindList {
				return vm.trap("E200", fmt.Sprintf("flat-map: function must return a list, got %s", tagName(result)))
			}
			for _, v := range result.Heap.Items {
				loop.results.add(v)
			}
		}
		loop.running = false
	}

	more := loop.next < len(loop.items)
	if loop.iter != nil {
		v := vm.iterNext(loop.iter.Heap.Iter, *loop.iter)
		if vm.iterErr != nil {
			return nil // reported by dispatchBuiltin
		}
		if more = v != nil; more {
			loop.current = *v
		} else {
			loop.iter.Heap.Iter.Done, loop.iter.Heap.Iter.Closed = true, true
		}
	} else if more {
		loop.current = loop.items[loop.next]
		loop.next++
	}

	fold := loop.kind == loopFold || loop.kind == loopForFold
	if !more {
		if fold {
			vm.push(loop.acc)
		} else {
			vm.push(ValList(loop.results.items()))
		}
		vm.finishTailCall()
		return nil
	}
	loop.running = true
	vm.ip = 0 // the body returns to the next step
	if fold {
		vm.push(loop.acc)
		vm.push(loop.current)
		return vm.doCallDynN(loop.fn, 2)
	}
	vm.push(loop.current)
	return vm.doCallDynN(loop.fn, 1)
}
