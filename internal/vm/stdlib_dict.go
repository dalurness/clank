package vm

import "fmt"

// ── std.dict ──

var dictBuiltins = map[string]NativeFunc{
	"dict.new": func(vm *VM, args []Value) (Value, error) { return ValDict(&Dict{}), nil },
	"dict.of": func(vm *VM, args []Value) (Value, error) {
		pairs, err := vm.listArg("dict.of", args[0])
		if err != nil {
			return Value{}, err
		}
		d := &Dict{}
		for _, p := range pairs {
			if p.Tag != TagHEAP || p.Heap.Kind != KindTuple || len(p.Heap.Items) != 2 {
				return Value{}, vm.trap("E002", "dict.of: expected a list of (key, value) pairs, got "+vm.runtimeTypeTag(p))
			}
			key, err := vm.dictKeyArg("dict.of", p.Heap.Items[0])
			if err != nil {
				return Value{}, err
			}
			d = d.set(key, p.Heap.Items[1])
		}
		return ValDict(d), nil
	},
	"dict.get": withDictKey("dict.get", func(vm *VM, d *Dict, key dictKey, _ []Value) (Value, error) {
		if v, ok := d.get(key); ok {
			return vm.some(v)
		}
		return vm.none()
	}),
	"dict.get-or": withDictKey("dict.get-or", func(vm *VM, d *Dict, key dictKey, rest []Value) (Value, error) {
		if v, ok := d.get(key); ok {
			return v, nil
		}
		return rest[0], nil
	}),
	"dict.has": withDictKey("dict.has", func(vm *VM, d *Dict, key dictKey, _ []Value) (Value, error) {
		_, ok := d.get(key)
		return ValBool(ok), nil
	}),
	"dict.set": withDictKey("dict.set", func(vm *VM, d *Dict, key dictKey, rest []Value) (Value, error) {
		return ValDict(d.set(key, rest[0])), nil
	}),
	"dict.del": withDictKey("dict.del", func(vm *VM, d *Dict, key dictKey, _ []Value) (Value, error) {
		return ValDict(d.del(key)), nil
	}),
	"dict.update": withDictKey("dict.update", func(vm *VM, d *Dict, key dictKey, rest []Value) (Value, error) {
		old, ok := d.get(key)
		if !ok {
			old = rest[0]
		}
		v, err := vm.callBuiltinFn(rest[1], []Value{old})
		if err != nil {
			return Value{}, err
		}
		return ValDict(d.set(key, v)), nil
	}),
	"dict.len": withDict("dict.len", func(vm *VM, d *Dict, _ []Value) (Value, error) { return ValInt(d.len), nil }),
	"dict.keys": withDict("dict.keys", func(vm *VM, d *Dict, _ []Value) (Value, error) {
		keys := make([]Value, 0, d.len)
		for _, e := range d.entries() {
			keys = append(keys, e.key.toValue())
		}
		return ValList(keys), nil
	}),
	"dict.vals": withDict("dict.vals", func(vm *VM, d *Dict, _ []Value) (Value, error) {
		vals := make([]Value, 0, d.len)
		for _, e := range d.entries() {
			vals = append(vals, e.value)
		}
		return ValList(vals), nil
	}),
	"dict.pairs": withDict("dict.pairs", func(vm *VM, d *Dict, _ []Value) (Value, error) { return ValList(d.pairs()), nil }),
	"dict.merge": withDict("dict.merge", func(vm *VM, d *Dict, rest []Value) (Value, error) {
		other, err := vm.dictArg("dict.merge", rest[0])
		if err != nil {
			return Value{}, err
		}
		for _, e := range other.entries() {
			d = d.set(e.key, e.value)
		}
		return ValDict(d), nil
	}),
	"dict.map-vals": withDict("dict.map-vals", func(vm *VM, d *Dict, rest []Value) (Value, error) {
		return vm.mapDict(d, func(v Value) (Value, error) { return vm.callBuiltinFn(rest[0], []Value{v}) })
	}),
	"dict.filter": withDict("dict.filter", func(vm *VM, d *Dict, rest []Value) (Value, error) {
		result := &Dict{}
		for _, e := range d.entries() {
			keep, err := vm.callBuiltinFn(rest[0], []Value{e.key.toValue(), e.value})
			if err != nil {
				return Value{}, err
			}
			if keep.Tag == TagBOOL && keep.BoolVal {
				result = result.set(e.key, e.value)
			}
		}
		return ValDict(result), nil
	}),
	// How dicts take part in show, eq and clone once a program implements
	// one of them, so that the values' own impls are used.
	"show$Dict": withDict("show", func(vm *VM, d *Dict, _ []Value) (Value, error) {
		shown, err := vm.dispatchMethodSync("show", []Value{ValList(d.pairs())})
		if err != nil {
			return Value{}, err
		}
		return ValStr("dict.of(" + ValueToString(shown) + ")"), nil
	}),
	"eq$Dict": withDict("eq", func(vm *VM, d *Dict, rest []Value) (Value, error) {
		other, err := vm.dictArg("eq", rest[0])
		if err != nil || d.len != other.len {
			return ValBool(false), err
		}
		for _, e := range d.entries() {
			v, ok := other.get(e.key)
			if !ok {
				return ValBool(false), nil
			}
			same, err := vm.dispatchMethodSync("eq", []Value{e.value, v})
			if err != nil || same.Tag != TagBOOL || !same.BoolVal {
				return ValBool(false), err
			}
		}
		return ValBool(true), nil
	}),
	"clone$Dict": withDict("clone", func(vm *VM, d *Dict, _ []Value) (Value, error) {
		return vm.mapDict(d, func(v Value) (Value, error) { return vm.dispatchMethodSync("clone", []Value{v}) })
	}),
	"col.count-by": func(vm *VM, args []Value) (Value, error) {
		items, err := vm.listArg("col.count-by", args[0])
		if err != nil {
			return Value{}, err
		}
		counts := &Dict{}
		for _, item := range items {
			k, err := vm.callBuiltinFn(args[1], []Value{item})
			if err != nil {
				return Value{}, err
			}
			key, err := vm.dictKeyArg("col.count-by", k)
			if err != nil {
				return Value{}, err
			}
			n, _ := counts.get(key)
			counts = counts.set(key, ValInt(n.IntVal+1))
		}
		return ValDict(counts), nil
	},
}

func (vm *VM) mapDict(d *Dict, fn func(Value) (Value, error)) (Value, error) {
	result := &Dict{}
	for _, e := range d.entries() {
		v, err := fn(e.value)
		if err != nil {
			return Value{}, err
		}
		result = result.set(e.key, v)
	}
	return ValDict(result), nil
}

// withDict checks that a builtin's first argument is a dict.
func withDict(name string, fn func(vm *VM, d *Dict, rest []Value) (Value, error)) NativeFunc {
	return func(vm *VM, args []Value) (Value, error) {
		d, err := vm.dictArg(name, args[0])
		if err != nil {
			return Value{}, err
		}
		return fn(vm, d, args[1:])
	}
}

// withDictKey does so for builtins that take a key second.
func withDictKey(name string, fn func(vm *VM, d *Dict, key dictKey, rest []Value) (Value, error)) NativeFunc {
	return withDict(name, func(vm *VM, d *Dict, rest []Value) (Value, error) {
		key, err := vm.dictKeyArg(name, rest[0])
		if err != nil {
			return Value{}, err
		}
		return fn(vm, d, key, rest[1:])
	})
}

func (vm *VM) dictArg(name string, v Value) (*Dict, error) {
	if v.Tag != TagHEAP || v.Heap.Kind != KindDict {
		return nil, vm.trap("E002", fmt.Sprintf("%s: expected Dict, got %s", name, vm.runtimeTypeTag(v)))
	}
	return v.Heap.Dict, nil
}

func (vm *VM) dictKeyArg(name string, v Value) (dictKey, error) {
	key, ok := dictKeyOf(v)
	if !ok {
		return key, vm.trap("E002", fmt.Sprintf("%s: dict keys are Str or Int, got %s", name, vm.runtimeTypeTag(v)))
	}
	return key, nil
}
