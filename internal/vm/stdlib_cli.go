package vm

import (
	"fmt"
	"os"
	"strings"
)

// ── std.cli — Command-line argument parsing ──

func (vm *VM) builtinCliArgs() error {
	args := os.Args[1:]
	root := vm.root()
	if root.testArgs != nil {
		args = root.testArgs
	}
	items := make([]Value, len(args))
	for i, a := range args {
		items[i] = ValStr(a)
	}
	vm.push(ValList(items))
	return nil
}

// isFlag tells an option or switch from a value; -5 and - are values.
func isFlag(arg string) bool {
	return len(arg) > 1 && arg[0] == '-' && !(arg[1] >= '0' && arg[1] <= '9' || arg[1] == '.')
}

// cliDecl is a declared option or switch.
type cliDecl struct {
	name, short string
	isSwitch    bool
	required    bool
	defVal      *string
}

func (vm *VM) cliDecls(list []Value) ([]cliDecl, error) {
	var decls []cliDecl
	for _, v := range list {
		if v.Tag != TagHEAP || v.Heap.Kind != KindRecord {
			return nil, vm.trap("E002", "cli.parse: expected a list of cli.opt and cli.switch, found "+vm.runtimeTypeTag(v))
		}
		f := v.Heap.Fields
		d := cliDecl{
			name:     f["name"].StrVal,
			short:    f["short"].StrVal,
			isSwitch: f["switch"].BoolVal,
			required: f["required"].BoolVal,
		}
		if def, ok := f["default"]; ok && isSomeTemplate(def) {
			d.defVal = &def.Heap.UFields[0].StrVal
		}
		decls = append(decls, d)
	}
	return decls, nil
}

// findCliDecl looks up what an argument such as --top or -t names.
func findCliDecl(decls []cliDecl, arg string) *cliDecl {
	long, isLong := strings.CutPrefix(arg, "--")
	for i, d := range decls {
		if isLong && long == d.name || !isLong && d.short != "" && arg == "-"+d.short {
			return &decls[i]
		}
	}
	return nil
}

func unknownOption(arg string, decls []cliDecl) string {
	if len(decls) == 0 {
		return fmt.Sprintf("unknown option %s; the program declares none", arg)
	}
	known := make([]string, len(decls))
	for i, d := range decls {
		known[i] = "--" + d.name
		if d.short != "" {
			known[i] += " (-" + d.short + ")"
		}
	}
	return fmt.Sprintf("unknown option %s; known: %s", arg, strings.Join(known, ", "))
}

// builtinCliParse raises on arguments that don't fit the declarations, so
// that a program can print its usage.
func (vm *VM) builtinCliParse() error {
	optsList, err := vm.popList()
	if err != nil {
		return err
	}
	decls, err := vm.cliDecls(optsList)
	if err != nil {
		return err
	}
	args := os.Args[1:]
	if root := vm.root(); root.testArgs != nil {
		args = root.testArgs
	}
	fail := func(message string) error { return vm.raiseOrTrap("E900", "cli.parse: "+message) }

	opts, flags := map[string]Value{}, map[string]Value{}
	var optsOrder, flagsOrder []string
	setOpt := func(name, value string) {
		if _, ok := opts[name]; !ok {
			optsOrder = append(optsOrder, name)
		}
		opts[name] = ValStr(value)
	}
	var positional []Value
	cmd := ""
	if len(args) > 0 {
		cmd = args[0]
	}

	for i := 0; i < len(args); i++ {
		if args[i] == "--" { // only positional arguments follow
			for _, arg := range args[i+1:] {
				positional = append(positional, ValStr(arg))
			}
			break
		}
		arg, value, hasValue := strings.Cut(args[i], "=")
		d := findCliDecl(decls, arg)
		switch {
		case d == nil && isFlag(args[i]):
			return fail(unknownOption(arg, decls))
		case d == nil:
			positional = append(positional, ValStr(args[i]))
		case d.isSwitch && hasValue:
			return fail(fmt.Sprintf("%s takes no value", arg))
		case d.isSwitch:
			if _, ok := flags[d.name]; !ok {
				flagsOrder = append(flagsOrder, d.name)
			}
			flags[d.name] = ValBool(true)
		case hasValue:
			setOpt(d.name, value)
		case i+1 < len(args) && !isFlag(args[i+1]):
			i++
			setOpt(d.name, args[i])
		case i+1 < len(args) && args[i+1] != "--":
			return fail(fmt.Sprintf("%s needs a value; for one that starts with a dash, write %s=%s", arg, arg, args[i+1]))
		default:
			return fail(fmt.Sprintf("%s needs a value", arg))
		}
	}

	for _, d := range decls {
		if _, ok := opts[d.name]; ok {
			continue
		}
		if d.defVal != nil {
			setOpt(d.name, *d.defVal)
		} else if d.required {
			return fail(fmt.Sprintf("required option --%s missing", d.name))
		}
	}

	vm.push(ValRecord(map[string]Value{
		"cmd":   ValStr(cmd),
		"args":  ValList(positional),
		"opts":  ValRecord(opts, optsOrder),
		"flags": ValRecord(flags, flagsOrder),
	}, []string{"cmd", "args", "opts", "flags"}))
	return nil
}

var cliBuiltins = map[string]NativeFunc{
	// cli.switch(name, short, desc) declares an option without a value.
	"cli.switch": func(vm *VM, args []Value) (Value, error) {
		for _, a := range args {
			if _, err := vm.strArg("cli.switch", a); err != nil {
				return Value{}, err
			}
		}
		return ValRecord(map[string]Value{
			"name":   args[0],
			"short":  args[1],
			"desc":   args[2],
			"switch": ValBool(true),
		}, []string{"name", "short", "desc", "switch"}), nil
	},
}

func (vm *VM) builtinCliOpt() error {
	desc, err := vm.popStr()
	if err != nil {
		return err
	}
	short, err := vm.popStr()
	if err != nil {
		return err
	}
	name, err := vm.popStr()
	if err != nil {
		return err
	}
	noneTag, _ := vm.findVariantTag("None")
	result := ValRecord(map[string]Value{
		"name":     ValStr(name),
		"short":    ValStr(short),
		"desc":     ValStr(desc),
		"required": ValBool(false),
		"default":  ValUnion(noneTag, nil),
	}, []string{"name", "short", "desc", "required", "default"})
	vm.push(result)
	return nil
}

func (vm *VM) builtinCliReq() error {
	rec, _ := vm.pop()
	if rec.Tag != TagHEAP || rec.Heap.Kind != KindRecord {
		return vm.trap("E002", "cli.req: expected option record")
	}
	if rec.Heap.Fields["switch"].BoolVal {
		return vm.trap("E002", "cli.req: a switch is off unless given, so it cannot be required")
	}
	newFields := make(map[string]Value)
	for k, v := range rec.Heap.Fields {
		newFields[k] = v
	}
	newFields["required"] = ValBool(true)
	order := make([]string, len(rec.Heap.FieldOrder))
	copy(order, rec.Heap.FieldOrder)
	vm.push(ValRecord(newFields, order))
	return nil
}

func (vm *VM) builtinCliDef() error {
	defStr, err := vm.popStr()
	if err != nil {
		return err
	}
	rec, _ := vm.pop()
	if rec.Tag != TagHEAP || rec.Heap.Kind != KindRecord {
		return vm.trap("E002", "cli.def: expected option record")
	}
	if rec.Heap.Fields["switch"].BoolVal {
		return vm.trap("E002", "cli.def: a switch is off unless given, so it has no default")
	}
	someTag, _ := vm.findVariantTag("Some")
	newFields := make(map[string]Value)
	for k, v := range rec.Heap.Fields {
		newFields[k] = v
	}
	newFields["default"] = ValUnion(someTag, []Value{ValStr(defStr)})
	order := make([]string, len(rec.Heap.FieldOrder))
	copy(order, rec.Heap.FieldOrder)
	vm.push(ValRecord(newFields, order))
	return nil
}

func (vm *VM) builtinCliGet() error {
	name, err := vm.popStr()
	if err != nil {
		return err
	}
	rec, _ := vm.pop()
	if rec.Tag != TagHEAP || rec.Heap.Kind != KindRecord {
		return vm.trap("E002", "cli.get: expected CliArgs record")
	}
	someTag, _ := vm.findVariantTag("Some")
	noneTag, _ := vm.findVariantTag("None")
	optsVal, ok := rec.Heap.Fields["opts"]
	if ok && optsVal.Tag == TagHEAP && optsVal.Heap.Kind == KindRecord {
		if v, found := optsVal.Heap.Fields[name]; found {
			vm.push(ValUnion(someTag, []Value{v}))
			return nil
		}
	}
	vm.push(ValUnion(noneTag, nil))
	return nil
}

func (vm *VM) builtinCliFlag() error {
	name, err := vm.popStr()
	if err != nil {
		return err
	}
	rec, _ := vm.pop()
	if rec.Tag != TagHEAP || rec.Heap.Kind != KindRecord {
		return vm.trap("E002", "cli.flag: expected CliArgs record")
	}
	flagsVal, ok := rec.Heap.Fields["flags"]
	if ok && flagsVal.Tag == TagHEAP && flagsVal.Heap.Kind == KindRecord {
		if _, found := flagsVal.Heap.Fields[name]; found {
			vm.push(ValBool(true))
			return nil
		}
	}
	vm.push(ValBool(false))
	return nil
}

func (vm *VM) builtinCliPos() error {
	idxVal, _ := vm.pop()
	rec, _ := vm.pop()
	if rec.Tag != TagHEAP || rec.Heap.Kind != KindRecord {
		return vm.trap("E002", "cli.pos: expected CliArgs record")
	}
	idx := numVal(idxVal)
	someTag, _ := vm.findVariantTag("Some")
	noneTag, _ := vm.findVariantTag("None")
	argsVal, ok := rec.Heap.Fields["args"]
	if ok && argsVal.Tag == TagHEAP && argsVal.Heap.Kind == KindList {
		if idx >= 0 && idx < len(argsVal.Heap.Items) {
			vm.push(ValUnion(someTag, []Value{argsVal.Heap.Items[idx]}))
			return nil
		}
	}
	vm.push(ValUnion(noneTag, nil))
	return nil
}
