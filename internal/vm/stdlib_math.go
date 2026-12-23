package vm

import "math"

// ── Math (math.*) ──

func (vm *VM) builtinMathAbs() error {
	v, err := vm.pop()
	if err != nil {
		return err
	}
	switch v.Tag {
	case TagINT:
		if v.IntVal < 0 {
			negated, err := vm.negate(v)
			if err != nil {
				return err
			}
			vm.push(negated)
		} else {
			vm.push(v)
		}
	case TagRAT:
		vm.push(ValRat(math.Abs(v.RatVal)))
	default:
		return vm.trap("E002", "math.abs: expected numeric type")
	}
	return nil
}

func (vm *VM) builtinMathMin() error {
	b, err := vm.pop()
	if err != nil {
		return err
	}
	a, err := vm.pop()
	if err != nil {
		return err
	}
	if !isNumber(a) || !isNumber(b) {
		return vm.trap("E002", "math.min: expected numeric type")
	}
	if compareNumbers(a, b) <= 0 {
		vm.push(a)
	} else {
		vm.push(b)
	}
	return nil
}

func (vm *VM) builtinMathMax() error {
	b, err := vm.pop()
	if err != nil {
		return err
	}
	a, err := vm.pop()
	if err != nil {
		return err
	}
	if !isNumber(a) || !isNumber(b) {
		return vm.trap("E002", "math.max: expected numeric type")
	}
	if compareNumbers(a, b) >= 0 {
		vm.push(a)
	} else {
		vm.push(b)
	}
	return nil
}

func (vm *VM) builtinMathFloor() error {
	v, err := vm.pop()
	if err != nil {
		return err
	}
	fv, ok := NumericValue(v)
	if !ok {
		return vm.trap("E002", "math.floor: expected numeric type")
	}
	if v.Tag == TagINT {
		vm.push(v)
		return nil
	}
	result, err := vm.ratToInt("math.floor", math.Floor(fv))
	if err != nil {
		return err
	}
	vm.push(result)
	return nil
}

func (vm *VM) builtinMathCeil() error {
	v, err := vm.pop()
	if err != nil {
		return err
	}
	fv, ok := NumericValue(v)
	if !ok {
		return vm.trap("E002", "math.ceil: expected numeric type")
	}
	if v.Tag == TagINT {
		vm.push(v)
		return nil
	}
	result, err := vm.ratToInt("math.ceil", math.Ceil(fv))
	if err != nil {
		return err
	}
	vm.push(result)
	return nil
}

func (vm *VM) builtinMathSqrt() error {
	v, err := vm.pop()
	if err != nil {
		return err
	}
	fv, ok := NumericValue(v)
	if !ok {
		return vm.trap("E002", "math.sqrt: expected numeric type")
	}
	if fv < 0 {
		return vm.trap("E003", "math.sqrt: negative argument")
	}
	vm.push(ValRat(math.Sqrt(fv)))
	return nil
}
