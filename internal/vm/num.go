package vm

import (
	"fmt"
	"math"
	"math/bits"
)

// ── Arithmetic and ordering shared by opcodes and stdlib ──

// arith applies one of + - * / % to two numbers. Two Ints are computed
// exactly in 64 bits and trap on overflow; if either operand is a Rat, the
// result is a Rat. A zero divisor is the caller's to handle.
func (vm *VM) arith(op byte, a, b Value) (Value, error) {
	if a.Tag == TagINT && b.Tag == TagINT {
		result, ok := intArith(op, a.IntVal, b.IntVal)
		if !ok {
			return Value{}, vm.trap("E003", fmt.Sprintf("integer overflow: %d %c %d", a.IntVal, op, b.IntVal))
		}
		return ValInt(result), nil
	}
	av, aok := NumericValue(a)
	bv, bok := NumericValue(b)
	if !aok || !bok {
		return Value{}, vm.trap("E002", fmt.Sprintf("expected numeric type: %s %c %s", tagName(a), op, tagName(b)))
	}
	var result float64
	switch op {
	case '+':
		result = av + bv
	case '-':
		result = av - bv
	case '*':
		result = av * bv
	case '/':
		result = av / bv
	case '%':
		result = math.Mod(av, bv)
	}
	if math.IsInf(result, 0) || math.IsNaN(result) {
		return Value{}, vm.trap("E003", "arithmetic overflow (rational)")
	}
	return ValRat(result), nil
}

// intArith computes a op b, reporting false when the result does not fit.
func intArith(op byte, a, b int) (int, bool) {
	switch op {
	case '+':
		r := a + b
		return r, (r > a) == (b > 0)
	case '-':
		r := a - b
		return r, (r < a) == (b > 0)
	case '*':
		hi, lo := bits.Mul64(absUint64(a), absUint64(b))
		negative := (a < 0) != (b < 0)
		if hi != 0 || lo > 1<<63 || (lo == 1<<63 && !negative) {
			return 0, false
		}
		if negative {
			return int(-lo), true
		}
		return int(lo), true
	case '/':
		return a / b, !(a == math.MinInt64 && b == -1)
	case '%':
		return a % b, true
	}
	return 0, false
}

func absUint64(n int) uint64 {
	if n < 0 {
		return -uint64(n)
	}
	return uint64(n)
}

func (vm *VM) negate(v Value) (Value, error) {
	switch v.Tag {
	case TagINT:
		return vm.arith('-', ValInt(0), v)
	case TagRAT:
		return ValRat(-v.RatVal), nil
	}
	return Value{}, vm.trap("E002", "expected numeric type, got "+tagName(v))
}

// binaryArith is the opcode form of arith.
func (vm *VM) binaryArith(op byte) error {
	b, err := vm.pop()
	if err != nil {
		return err
	}
	a, err := vm.pop()
	if err != nil {
		return err
	}
	if bv, ok := NumericValue(b); ok && bv == 0 && (op == '/' || op == '%') {
		if _, ok := NumericValue(a); ok {
			message := "division by zero"
			if op == '%' {
				message = "division by zero (mod)"
			}
			return vm.raiseOrTrap("E003", message)
		}
	}
	result, err := vm.arith(op, a, b)
	if err != nil {
		return err
	}
	vm.push(result)
	return nil
}

// ratToInt converts a whole Rat to an Int, trapping when it is out of range.
func (vm *VM) ratToInt(name string, f float64) (Value, error) {
	if !(f >= -(1<<63) && f < 1<<63) {
		return Value{}, vm.trap("E003", fmt.Sprintf("%s: %g does not fit in Int", name, f))
	}
	return ValInt(int(f)), nil
}

// compareNumbers orders two numbers exactly: an Int is never rounded to a
// Rat to compare it. NaN sorts after every other number so that sorting
// stays well defined.
func compareNumbers(a, b Value) int {
	switch {
	case a.Tag == TagINT && b.Tag == TagINT:
		return order(a.IntVal, b.IntVal)
	case a.Tag == TagINT:
		return compareIntRat(a.IntVal, b.RatVal)
	case b.Tag == TagINT:
		return -compareIntRat(b.IntVal, a.RatVal)
	}
	if aNaN, bNaN := math.IsNaN(a.RatVal), math.IsNaN(b.RatVal); aNaN || bNaN {
		return orderBool(aNaN, bNaN)
	}
	return order(a.RatVal, b.RatVal)
}

func compareIntRat(i int, r float64) int {
	switch {
	case math.IsNaN(r) || r >= 1<<63:
		return -1
	case r < -(1 << 63):
		return 1
	}
	whole := math.Trunc(r)
	if c := order(i, int(whole)); c != 0 {
		return c
	}
	return order(whole, r)
}

func order[T int | float64 | string | byte](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func orderBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}

func isNumber(v Value) bool { return v.Tag == TagINT || v.Tag == TagRAT }

func isUnion(v Value) bool { return v.Tag == TagHEAP && v.Heap.Kind == KindUnion }

// compareValues is the single definition of order in the language: < > <= >=,
// cmp, sorting and min/max all use it. It returns a negative, zero or positive
// number, and traps when the values have no order. Numbers compare by value,
// strings by bytes, false before true, tuples and lists element by element,
// records field by field in name order. Variants, and any type with an Ord
// impl in the program, go through that impl.
func (vm *VM) compareValues(a, b Value) (int, error) {
	if isNumber(a) && isNumber(b) {
		return compareNumbers(a, b), nil
	}
	if a.Tag != b.Tag {
		return 0, vm.notComparable(a, b)
	}
	switch a.Tag {
	case TagSTR:
		return order(a.StrVal, b.StrVal), nil
	case TagBOOL:
		return orderBool(a.BoolVal, b.BoolVal), nil
	case TagBYTE:
		return order(a.ByteVal, b.ByteVal), nil
	case TagUNIT:
		return 0, nil
	case TagHEAP:
		if a.Heap.Kind != b.Heap.Kind {
			return 0, vm.notComparable(a, b)
		}
		if vm.hasUserImpl("cmp", a) {
			return vm.compareByImpl(a, b)
		}
		switch a.Heap.Kind {
		case KindList, KindTuple:
			return vm.compareItems(a.Heap.Items, b.Heap.Items)
		case KindRecord:
			return vm.compareRecords(a.Heap.Fields, b.Heap.Fields)
		}
	}
	return 0, vm.notComparable(a, b)
}

func (vm *VM) compareItems(a, b []Value) (int, error) {
	for i := 0; i < len(a) && i < len(b); i++ {
		if c, err := vm.compareValues(a[i], b[i]); c != 0 || err != nil {
			return c, err
		}
	}
	return order(len(a), len(b)), nil
}

func (vm *VM) compareRecords(a, b map[string]Value) (int, error) {
	aKeys, bKeys := sortedKeys(a), sortedKeys(b)
	for i := 0; i < len(aKeys) && i < len(bKeys); i++ {
		if c := order(aKeys[i], bKeys[i]); c != 0 {
			return c, nil
		}
	}
	if c := order(len(aKeys), len(bKeys)); c != 0 {
		return c, nil
	}
	for _, k := range aKeys {
		if c, err := vm.compareValues(a[k], b[k]); c != 0 || err != nil {
			return c, err
		}
	}
	return 0, nil
}

// hasUserImpl reports whether the program itself, rather than the runtime,
// implements method for v's type.
func (vm *VM) hasUserImpl(method string, v Value) bool {
	wordID, ok := vm.dispatchTbl[method][vm.runtimeTypeTag(v)]
	if !ok {
		return false
	}
	_, compiled := vm.wordMap[wordID]
	return compiled
}

func (vm *VM) compareByImpl(a, b Value) (int, error) {
	r, err := vm.dispatchMethodSync("cmp", []Value{a, b})
	if err != nil {
		return 0, err
	}
	if c, ok := vm.orderingValue(r); ok {
		return c, nil
	}
	return 0, vm.trap("E002", "cmp must return an Ordering (Lt, Eq_ or Gt), got "+vm.runtimeTypeTag(r))
}

func (vm *VM) notComparable(a, b Value) error {
	at, bt := vm.runtimeTypeTag(a), vm.runtimeTypeTag(b)
	if isUnion(a) && isUnion(b) {
		return vm.trap("E212", fmt.Sprintf("no impl of 'cmp' for variant '%s' (its type needs `deriving (Ord)`)", at))
	}
	if at != bt {
		return vm.trap("E002", fmt.Sprintf("cannot compare %s with %s", at, bt))
	}
	return vm.trap("E002", fmt.Sprintf("values of type %s have no order", at))
}

// orderingValue reads an Ordering as -1, 0 or 1.
func (vm *VM) orderingValue(v Value) (int, bool) {
	if !isUnion(v) {
		return 0, false
	}
	switch vm.runtimeTypeTag(v) {
	case "Lt":
		return -1, true
	case "Eq_":
		return 0, true
	case "Gt":
		return 1, true
	}
	return 0, false
}

// compareOp is the opcode form of compareValues.
func (vm *VM) compareOp(holds func(c int) bool) error {
	b, err := vm.pop()
	if err != nil {
		return err
	}
	a, err := vm.pop()
	if err != nil {
		return err
	}
	c, err := vm.compareValues(a, b)
	if err != nil {
		return err
	}
	vm.push(ValBool(holds(c)))
	return nil
}
