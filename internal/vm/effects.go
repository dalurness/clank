package vm

import (
	"slices"

	"github.com/dalurness/clank/internal/compiler"
)

// ── Effect handlers ──
//
// `handle e { return x -> r, op a resume k -> b }` compiles to functions: e,
// the return arm and one per operation. HANDLE calls e in a frame of its
// own, above a frame that ends the handler. Performing an operation cuts
// everything from that frame up off the stacks. The cut-off piece is the
// continuation k; the arm is called in its place. Calling k puts a copy
// back on top of the stacks, returning to whoever called k, so an arm can
// resume any number of times and use what comes back.

const handleWordID = -3

// handleWord is where the handled expression returns to. Its local holds
// the return arm.
var handleWord = &compiler.BytecodeWord{
	Name: "(handle)", WordID: handleWordID, LocalCount: 2, NumParams: -1,
	Code: []byte{compiler.OpHANDLE_END},
}

// opHandle starts a handle expression. On the stack are the functions of
// the operation arms, the return arm (or unit) and the handled expression.
func (vm *VM) opHandle(code []byte) error {
	tail := vm.readU8(code) == 1
	n := int(vm.readU8(code))
	arms := make([]HandlerFrame, n)
	for i := range arms {
		arms[i].EffectID = int(vm.readU16(code))
		arms[i].Arity = int(vm.readU8(code))
	}
	body, _ := vm.pop()
	returnArm, _ := vm.pop()
	for i := n - 1; i >= 0; i-- {
		arms[i].Arm, _ = vm.pop()
	}
	call := vm.doCall
	if tail && len(vm.callStack) > 0 {
		call = vm.doTailCall
	}
	if err := call(handleWordID); err != nil {
		return err
	}
	data, calls, handlers := len(vm.dataStack), len(vm.callStack)-1, len(vm.handlerStack)
	for i := range arms {
		arms[i].DataStackDepth, arms[i].CallStackDepth, arms[i].HandlerStackDepth = data, calls, handlers
	}
	vm.currentFrame().Locals[0] = returnArm
	vm.currentFrame().Locals[1] = ValInt(n)
	vm.handlerStack = append(vm.handlerStack, arms...)
	return vm.doCallDynN(body, 0)
}

// opHandleEnd removes the handlers once the handled expression has a value,
// and passes that to the return arm.
func (vm *VM) opHandleEnd() error {
	locals := vm.currentFrame().Locals
	vm.handlerStack = vm.handlerStack[:len(vm.handlerStack)-locals[1].IntVal]
	if locals[0].Tag == TagUNIT {
		vm.doReturn()
		return nil
	}
	return vm.doTailCallDynN(locals[0], 1)
}

// perform hands control to the innermost handler of an operation. found is
// false when there is none.
func (vm *VM) perform(effectID int, args []Value) (found bool, err error) {
	i := len(vm.handlerStack) - 1
	for i >= 0 && vm.handlerStack[i].EffectID != effectID {
		i--
	}
	if i < 0 {
		return false, nil
	}
	h := vm.handlerStack[i]

	cont := &ContinuationData{
		DataStack:        slices.Clone(vm.dataStack[h.DataStackDepth:]),
		CallStack:        slices.Clone(vm.callStack[h.CallStackDepth:]),
		HandlerStack:     slices.Clone(vm.handlerStack[h.HandlerStackDepth:]),
		IP:               vm.ip,
		WordID:           vm.currentWord.WordID,
		BaseDataDepth:    h.DataStackDepth,
		BaseCallDepth:    h.CallStackDepth,
		BaseHandlerDepth: h.HandlerStackDepth,
		InBuiltin:        slices.ContainsFunc(vm.nativeDepths, func(d int) bool { return d > h.CallStackDepth }),
	}
	vm.dataStack = vm.dataStack[:h.DataStackDepth]
	vm.callStack = vm.callStack[:h.CallStackDepth]
	vm.handlerStack = vm.handlerStack[:h.HandlerStackDepth]

	// The arm's value becomes the value of the handle expression.
	vm.returnTo(cont.CallStack[0])
	for i := range h.Arity {
		if i < len(args) {
			vm.push(args[i])
		} else {
			vm.push(ValUnit())
		}
	}
	vm.push(ValContinuation(cont))
	err = vm.doCallDynN(h.Arm, h.Arity+1)
	vm.transferGen++
	vm.transferDepth = h.CallStackDepth
	vm.transferData = len(vm.dataStack)
	return true, err
}

// returnTo continues where a frame that is no longer on the stack would
// have returned.
func (vm *VM) returnTo(f CallFrame) {
	vm.currentWord, vm.ip = vm.wordMap[f.ReturnWordID], f.ReturnIP
}

// resume calls a continuation with the argument on top of the stack.
func (vm *VM) resume(cont *ContinuationData, tail bool) error {
	if cont.InBuiltin {
		return vm.trap("E026", "cannot resume: the effect was performed inside a callback of a library function, which has already stopped (for loops, map, filter, fold and flat-map can be resumed)")
	}
	value, err := vm.pop()
	if err != nil {
		return err
	}
	if tail {
		if n := len(vm.callStack); n > 0 {
			caller := vm.callStack[n-1]
			vm.callStack = vm.callStack[:n-1]
			vm.returnTo(caller)
		} else {
			vm.ip = len(vm.currentWord.Code)
		}
	}
	calls, data, handlers := len(vm.callStack), len(vm.dataStack), len(vm.handlerStack)
	if calls+len(cont.CallStack) > maxCallDepth {
		return vm.trap("E008", "stack overflow: max call depth exceeded")
	}
	for i, f := range cont.CallStack {
		f.Locals = copyLocals(f.Locals)
		if f.Loop != nil {
			loop := *f.Loop
			f.Loop = &loop
		}
		if i == 0 {
			f.ReturnIP, f.ReturnWordID = vm.ip, vm.currentWord.WordID
		}
		vm.callStack = append(vm.callStack, f)
	}
	for _, h := range cont.HandlerStack {
		h.DataStackDepth += data - cont.BaseDataDepth
		h.CallStackDepth += calls - cont.BaseCallDepth
		h.HandlerStackDepth += handlers - cont.BaseHandlerDepth
		vm.handlerStack = append(vm.handlerStack, h)
	}
	vm.dataStack = append(vm.dataStack, cont.DataStack...)
	vm.push(value)
	vm.currentWord, vm.ip = vm.wordMap[cont.WordID], cont.IP
	return nil
}
