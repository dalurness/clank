package vm

import "fmt"

// ── Assertions (assert, assert-eq) ──
//
// A failed assertion is a trap, not a raise: a `handle` around the code under
// test cannot swallow it and turn a failing test green.

func (vm *VM) builtinAssert() error {
	cond, err := vm.popBool()
	if err != nil {
		return err
	}
	if !cond {
		return vm.trap("E023", "assert failed")
	}
	vm.push(ValUnit())
	return nil
}

func (vm *VM) builtinAssertEq() error {
	expected, err := vm.pop()
	if err != nil {
		return err
	}
	actual, err := vm.pop()
	if err != nil {
		return err
	}
	if !ValuesEqual(actual, expected) {
		trap := vm.trap("E023", fmt.Sprintf("assert-eq failed: expected %s, got %s",
			valueLiteral(expected), valueLiteral(actual)))
		trap.Expected = valueLiteral(expected)
		trap.Actual = valueLiteral(actual)
		return trap
	}
	vm.push(ValUnit())
	return nil
}

// valueLiteral renders a value for a failure message. A top-level string is
// quoted so that "1" and 1, or a trailing space, can be told apart.
func valueLiteral(v Value) string {
	if v.Tag == TagSTR {
		return fmt.Sprintf("%q", v.StrVal)
	}
	return ValueToString(v)
}
