package vm

import (
	"fmt"

	"github.com/dalurness/clank/internal/compiler"
)

// ── Library functions written as plain Go functions ──

// native is a library function that gets its arguments in order and returns
// its result, rather than using the stack.
type native struct {
	arity int
	fn    NativeFunc
}

// natives holds them by word ID.
var natives = map[int]native{}

func init() {
	for _, table := range []map[string]NativeFunc{dictBuiltins, utilBuiltins, fileBuiltins, jsonBuiltins, cliBuiltins} {
		for name, fn := range table {
			id, arity, ok := compiler.BuiltinWord(name)
			if !ok {
				panic("vm: the compiler doesn't know the builtin " + name)
			}
			natives[id] = native{arity, fn}
		}
	}
}

func (vm *VM) callLibrary(n native) error {
	// A function without parameters is called with unit, which the compiler
	// does not push.
	args := make([]Value, n.arity)
	for i := n.arity - 1; i >= 0; i-- {
		var err error
		if args[i], err = vm.pop(); err != nil {
			return err
		}
	}
	result, err := n.fn(vm, args)
	if err != nil {
		return err
	}
	vm.push(result)
	return nil
}

// raise is raiseOrTrap for functions that return their result: what it
// returns always ends the function.
func (vm *VM) raise(code, message string) error {
	if err := vm.raiseOrTrap(code, message); err != nil {
		return err
	}
	return errTransfer
}

func (vm *VM) some(v Value) (Value, error) {
	tag, err := vm.findVariantTag("Some")
	return ValUnion(tag, []Value{v}), err
}

func (vm *VM) none() (Value, error) {
	tag, err := vm.findVariantTag("None")
	return ValUnion(tag, nil), err
}

func (vm *VM) listArg(name string, v Value) ([]Value, error) {
	if v.Tag != TagHEAP || v.Heap.Kind != KindList {
		return nil, vm.trap("E002", fmt.Sprintf("%s: expected List, got %s", name, vm.runtimeTypeTag(v)))
	}
	return v.Heap.Items, nil
}

func (vm *VM) strArg(name string, v Value) (string, error) {
	if v.Tag != TagSTR {
		return "", vm.trap("E002", fmt.Sprintf("%s: expected Str, got %s", name, vm.runtimeTypeTag(v)))
	}
	return v.StrVal, nil
}

func (vm *VM) intArg(name string, v Value) (int, error) {
	if v.Tag != TagINT {
		return 0, vm.trap("E002", fmt.Sprintf("%s: expected Int, got %s", name, vm.runtimeTypeTag(v)))
	}
	return v.IntVal, nil
}

func (vm *VM) numArg(name string, v Value) (float64, error) {
	n, ok := NumericValue(v)
	if !ok {
		return 0, vm.trap("E002", fmt.Sprintf("%s: expected a number, got %s", name, vm.runtimeTypeTag(v)))
	}
	return n, nil
}

// onStr makes a builtin of a function on strings.
func onStr(name string, fn func(s string) Value) NativeFunc {
	return func(vm *VM, args []Value) (Value, error) {
		s, err := vm.strArg(name, args[0])
		if err != nil {
			return Value{}, err
		}
		return fn(s), nil
	}
}
