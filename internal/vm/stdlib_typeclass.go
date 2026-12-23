package vm

import (
	"sort"
	"strings"

	"github.com/dalurness/clank/internal/ast"
)

// ── Typeclass builtins (show, eq, clone, cmp for compound types) ──

// builtinCmp implements cmp for every type the runtime orders itself.
func (vm *VM) builtinCmp() error {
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
	name := "Eq_"
	if c < 0 {
		name = "Lt"
	} else if c > 0 {
		name = "Gt"
	}
	tag, err := vm.findVariantTag(name)
	if err != nil {
		return err
	}
	vm.push(ValUnion(tag, nil))
	return nil
}

// defaultMethod gives show, eq and clone for a value whose type has no impl of
// its own: what they do in a program without impls, except that the parts of
// a variant still use theirs. ok is false for every other method.
func (vm *VM) defaultMethod(name string, args []Value) (result Value, ok bool, err error) {
	args = append([]Value(nil), args...)
	fields := func(v Value) []Value {
		if v.Tag == TagHEAP && v.Heap.Kind == KindUnion {
			return v.Heap.UFields
		}
		return nil
	}
	switch name {
	case "show":
		parts := make([]string, len(fields(args[0])))
		if len(parts) == 0 {
			return ValStr(ValueToString(args[0])), true, nil
		}
		for i, f := range fields(args[0]) {
			shown, err := vm.dispatchMethodSync("show", []Value{f})
			if err != nil {
				return Value{}, true, err
			}
			parts[i] = ValueToString(shown)
		}
		return ValStr(ast.SourceName(vm.runtimeTypeTag(args[0])) + "(" + strings.Join(parts, ", ") + ")"), true, nil
	case "eq":
		if len(args) != 2 {
			return Value{}, false, nil
		}
		a, b := fields(args[0]), fields(args[1])
		if len(a) == 0 || len(a) != len(b) || args[0].Heap.VariantTag != args[1].Heap.VariantTag {
			return ValBool(ValuesEqual(args[0], args[1])), true, nil
		}
		for i := range a {
			same, err := vm.dispatchMethodSync("eq", []Value{a[i], b[i]})
			if err != nil {
				return Value{}, true, err
			}
			if same.Tag != TagBOOL || !same.BoolVal {
				return ValBool(false), true, nil
			}
		}
		return ValBool(true), true, nil
	case "clone":
		src := fields(args[0])
		if len(src) == 0 {
			return args[0], true, nil
		}
		cloned := make([]Value, len(src))
		for i, f := range src {
			if cloned[i], err = vm.dispatchMethodSync("clone", []Value{f}); err != nil {
				return Value{}, true, err
			}
		}
		return ValUnion(args[0].Heap.VariantTag, cloned), true, nil
	}
	return Value{}, false, nil
}

func (vm *VM) builtinShowRecord() error {
	rec, _ := vm.pop()
	if rec.Tag != TagHEAP || rec.Heap.Kind != KindRecord {
		return vm.trap("E002", "show$Record: expected record")
	}
	keys := sortedKeys(rec.Heap.Fields)
	parts := make([]string, len(keys))
	for i, k := range keys {
		v := rec.Heap.Fields[k]
		shown, err := vm.dispatchMethodSync("show", []Value{v})
		if err != nil {
			return err
		}
		if shown.Tag != TagSTR {
			return vm.trap("E002", "show$Record: show did not return Str")
		}
		parts[i] = k + ": " + shown.StrVal
	}
	vm.push(ValStr("{" + strings.Join(parts, ", ") + "}"))
	return nil
}

func (vm *VM) builtinEqRecord() error {
	b, _ := vm.pop()
	a, _ := vm.pop()
	if a.Tag != TagHEAP || a.Heap.Kind != KindRecord || b.Tag != TagHEAP || b.Heap.Kind != KindRecord {
		vm.push(ValBool(false))
		return nil
	}
	if len(a.Heap.Fields) != len(b.Heap.Fields) {
		vm.push(ValBool(false))
		return nil
	}
	for k, av := range a.Heap.Fields {
		bv, ok := b.Heap.Fields[k]
		if !ok {
			vm.push(ValBool(false))
			return nil
		}
		result, err := vm.dispatchMethodSync("eq", []Value{av, bv})
		if err != nil {
			return err
		}
		if result.Tag != TagBOOL || !result.BoolVal {
			vm.push(ValBool(false))
			return nil
		}
	}
	vm.push(ValBool(true))
	return nil
}

func (vm *VM) builtinCloneRecord() error {
	rec, _ := vm.pop()
	if rec.Tag != TagHEAP || rec.Heap.Kind != KindRecord {
		return vm.trap("E002", "clone$Record: expected record")
	}
	newFields := make(map[string]Value, len(rec.Heap.Fields))
	for k, v := range rec.Heap.Fields {
		cloned, err := vm.dispatchMethodSync("clone", []Value{v})
		if err != nil {
			return err
		}
		newFields[k] = cloned
	}
	vm.push(ValRecord(newFields, rec.Heap.FieldOrder))
	return nil
}

func (vm *VM) builtinShowList() error {
	lst, _ := vm.pop()
	if lst.Tag != TagHEAP || lst.Heap.Kind != KindList {
		return vm.trap("E002", "show$List: expected list")
	}
	parts := make([]string, len(lst.Heap.Items))
	for i, item := range lst.Heap.Items {
		shown, err := vm.dispatchMethodSync("show", []Value{item})
		if err != nil {
			return err
		}
		if shown.Tag != TagSTR {
			return vm.trap("E002", "show$List: show did not return Str")
		}
		parts[i] = shown.StrVal
	}
	vm.push(ValStr("[" + strings.Join(parts, ", ") + "]"))
	return nil
}

func (vm *VM) builtinEqList() error {
	b, _ := vm.pop()
	a, _ := vm.pop()
	if a.Tag != TagHEAP || a.Heap.Kind != KindList || b.Tag != TagHEAP || b.Heap.Kind != KindList {
		vm.push(ValBool(false))
		return nil
	}
	if len(a.Heap.Items) != len(b.Heap.Items) {
		vm.push(ValBool(false))
		return nil
	}
	for i := range a.Heap.Items {
		r, err := vm.dispatchMethodSync("eq", []Value{a.Heap.Items[i], b.Heap.Items[i]})
		if err != nil {
			return err
		}
		if r.Tag != TagBOOL || !r.BoolVal {
			vm.push(ValBool(false))
			return nil
		}
	}
	vm.push(ValBool(true))
	return nil
}

func (vm *VM) builtinCloneList() error {
	lst, _ := vm.pop()
	if lst.Tag != TagHEAP || lst.Heap.Kind != KindList {
		return vm.trap("E002", "clone$List: expected list")
	}
	cloned := make([]Value, len(lst.Heap.Items))
	for i, item := range lst.Heap.Items {
		c, err := vm.dispatchMethodSync("clone", []Value{item})
		if err != nil {
			return err
		}
		cloned[i] = c
	}
	vm.push(ValList(cloned))
	return nil
}

func (vm *VM) builtinShowTuple() error {
	tup, _ := vm.pop()
	if tup.Tag != TagHEAP || tup.Heap.Kind != KindTuple {
		return vm.trap("E002", "show$Tuple: expected tuple")
	}
	parts := make([]string, len(tup.Heap.Items))
	for i, item := range tup.Heap.Items {
		shown, err := vm.dispatchMethodSync("show", []Value{item})
		if err != nil {
			return err
		}
		if shown.Tag != TagSTR {
			return vm.trap("E002", "show$Tuple: show did not return Str")
		}
		parts[i] = shown.StrVal
	}
	vm.push(ValStr("(" + strings.Join(parts, ", ") + ")"))
	return nil
}

func (vm *VM) builtinEqTuple() error {
	b, _ := vm.pop()
	a, _ := vm.pop()
	if a.Tag != TagHEAP || a.Heap.Kind != KindTuple || b.Tag != TagHEAP || b.Heap.Kind != KindTuple {
		vm.push(ValBool(false))
		return nil
	}
	if len(a.Heap.Items) != len(b.Heap.Items) {
		vm.push(ValBool(false))
		return nil
	}
	for i := range a.Heap.Items {
		r, err := vm.dispatchMethodSync("eq", []Value{a.Heap.Items[i], b.Heap.Items[i]})
		if err != nil {
			return err
		}
		if r.Tag != TagBOOL || !r.BoolVal {
			vm.push(ValBool(false))
			return nil
		}
	}
	vm.push(ValBool(true))
	return nil
}

func (vm *VM) builtinCloneTuple() error {
	tup, _ := vm.pop()
	if tup.Tag != TagHEAP || tup.Heap.Kind != KindTuple {
		return vm.trap("E002", "clone$Tuple: expected tuple")
	}
	cloned := make([]Value, len(tup.Heap.Items))
	for i, item := range tup.Heap.Items {
		c, err := vm.dispatchMethodSync("clone", []Value{item})
		if err != nil {
			return err
		}
		cloned[i] = c
	}
	vm.push(ValTuple(cloned))
	return nil
}

func (vm *VM) builtinCloneRef() error {
	v, _ := vm.pop()
	if v.Tag != TagHEAP || v.Heap.Kind != KindRef {
		return vm.trap("E002", "clone$Ref: expected Ref")
	}
	v.Heap.Ref.HandleCount++
	vm.push(ValRef(v.Heap.Ref))
	return nil
}

func (vm *VM) builtinCloneTVar() error {
	v, _ := vm.pop()
	if v.Tag != TagHEAP || v.Heap.Kind != KindTVar {
		return vm.trap("E002", "clone$TVar: expected TVar")
	}
	v.Heap.TVar.HandleCount++
	vm.push(ValTVarVal(v.Heap.TVar))
	return nil
}

func sortedKeys(fields map[string]Value) []string {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
