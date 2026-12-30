package vm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
)

// ── JSON (json.*) ──

func (vm *VM) builtinJsonEnc() error {
	v, err := vm.pop()
	if err != nil {
		return err
	}
	goVal := valueToGo(v)
	data, jsonErr := encodeJSON(goVal)
	if jsonErr != nil {
		return vm.trap("E901", fmt.Sprintf("json.enc: %v", jsonErr))
	}
	vm.push(ValStr(string(data)))
	return nil
}

func (vm *VM) builtinJsonDec() error {
	s, err := vm.popStr()
	if err != nil {
		return err
	}
	var raw interface{}
	if jsonErr := decodeJSON(s, &raw); jsonErr != nil {
		return vm.raiseOrTrap("E901", fmt.Sprintf("json.dec: %v", jsonErr))
	}
	v, convErr := goToValue(raw)
	if convErr != nil {
		return vm.raiseOrTrap("E901", fmt.Sprintf("json.dec: %v", convErr))
	}
	vm.push(v)
	return nil
}

// decodeJSON is json.Unmarshal with numbers kept as written, because decoding
// them as float64 would round integers beyond 2^53.
func decodeJSON(s string, out *interface{}) error {
	var whole json.RawMessage
	if err := json.Unmarshal([]byte(s), &whole); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(whole))
	dec.UseNumber()
	return dec.Decode(out)
}

// jsonNumber converts a JSON number: one written without a decimal point or
// exponent becomes an Int if it is in range, all others a Rat. A number too
// large even for Rat is an error.
func jsonNumber(n json.Number) (Value, error) {
	if i, err := strconv.ParseInt(n.String(), 10, 64); err == nil {
		return ValInt(int(i)), nil
	}
	f, err := n.Float64()
	if err != nil {
		return Value{}, fmt.Errorf("number %s is out of range", n)
	}
	return ValRat(f), nil
}

func (vm *VM) builtinJsonGet() error {
	key, err := vm.popStr()
	if err != nil {
		return err
	}
	obj, err := vm.pop()
	if err != nil {
		return err
	}
	if obj.Tag == TagHEAP && obj.Heap.Kind == KindRecord {
		if val, ok := obj.Heap.Fields[key]; ok {
			someTag, _ := vm.findVariantTag("Some")
			vm.push(ValUnion(someTag, []Value{val}))
		} else {
			noneTag, _ := vm.findVariantTag("None")
			vm.push(ValUnion(noneTag, nil))
		}
		return nil
	}
	if obj.Tag == TagHEAP && obj.Heap.Kind == KindDict {
		return vm.trap("E901", "json.get: expected a record, got a Dict; use dict.get")
	}
	noneTag, _ := vm.findVariantTag("None")
	vm.push(ValUnion(noneTag, nil))
	return nil
}

func (vm *VM) builtinJsonSet() error {
	val, err := vm.pop()
	if err != nil {
		return err
	}
	key, err := vm.popStr()
	if err != nil {
		return err
	}
	obj, err := vm.pop()
	if err != nil {
		return err
	}
	if obj.Tag != TagHEAP || obj.Heap.Kind != KindRecord {
		return vm.trap("E901", "json.set: expected record")
	}
	newFields := make(map[string]Value)
	newOrder := make([]string, len(obj.Heap.FieldOrder))
	copy(newOrder, obj.Heap.FieldOrder)
	for k, v := range obj.Heap.Fields {
		newFields[k] = v
	}
	if _, exists := newFields[key]; !exists {
		newOrder = append(newOrder, key)
	}
	newFields[key] = val
	vm.push(ValRecord(newFields, newOrder))
	return nil
}

func (vm *VM) builtinJsonKeys() error {
	obj, err := vm.pop()
	if err != nil {
		return err
	}
	if obj.Tag != TagHEAP || obj.Heap.Kind != KindRecord {
		return vm.trap("E901", "json.keys: expected record")
	}
	order := obj.Heap.FieldOrder
	if len(order) == 0 {
		for k := range obj.Heap.Fields {
			order = append(order, k)
		}
		sort.Strings(order)
	}
	items := make([]Value, len(order))
	for i, k := range order {
		items[i] = ValStr(k)
	}
	vm.push(ValList(items))
	return nil
}

func (vm *VM) builtinJsonMerge() error {
	b, err := vm.pop()
	if err != nil {
		return err
	}
	a, err := vm.pop()
	if err != nil {
		return err
	}
	if a.Tag != TagHEAP || a.Heap.Kind != KindRecord || b.Tag != TagHEAP || b.Heap.Kind != KindRecord {
		return vm.trap("E901", "json.merge: expected two records")
	}
	newFields := make(map[string]Value)
	var newOrder []string
	for _, k := range a.Heap.FieldOrder {
		newFields[k] = a.Heap.Fields[k]
		newOrder = append(newOrder, k)
	}
	for _, k := range b.Heap.FieldOrder {
		if _, exists := newFields[k]; !exists {
			newOrder = append(newOrder, k)
		}
		newFields[k] = b.Heap.Fields[k]
	}
	vm.push(ValRecord(newFields, newOrder))
	return nil
}

// ── Typed decoding (json.as / json.or) ──

// json.as(raw, shape) -> shape's type
// Validates raw against a template value that doubles as the schema:
// json.as(json.dec(body), {name: "", age: 0, tags: [""]}) yields a record
// the checker knows as {name: Str, age: Int, tags: [Str]}. Template
// fields of Some(exemplar) are optional (missing -> None). Extra JSON
// fields are dropped. Mismatches raise E901 with a path.
func (vm *VM) builtinJsonAs() error {
	tmpl, err := vm.pop()
	if err != nil {
		return err
	}
	raw, err := vm.pop()
	if err != nil {
		return err
	}
	out, msg := vm.validateJSON(raw, tmpl, "", false)
	if msg != "" {
		return vm.raiseOrTrap("E901", "json.as: "+msg)
	}
	vm.push(out)
	return nil
}

// json.or(raw, defaults) -> defaults' type
// Like json.as but lenient: a missing or mismatched field takes the
// template's value instead of raising. Never fails.
func (vm *VM) builtinJsonOr() error {
	tmpl, err := vm.pop()
	if err != nil {
		return err
	}
	raw, err := vm.pop()
	if err != nil {
		return err
	}
	out, _ := vm.validateJSON(raw, tmpl, "", true)
	vm.push(out)
	return nil
}

func jsonTypeName(v Value) string {
	switch v.Tag {
	case TagINT:
		return "Int"
	case TagRAT:
		return "Rat"
	case TagBOOL:
		return "Bool"
	case TagSTR:
		return "Str"
	case TagUNIT:
		return "null"
	case TagHEAP:
		switch v.Heap.Kind {
		case KindRecord, KindDict:
			return "record"
		case KindList:
			return "list"
		case KindTuple:
			return "tuple"
		case KindUnion:
			if len(activeVariantNames) > v.Heap.VariantTag {
				return activeVariantNames[v.Heap.VariantTag]
			}
			return "union"
		}
		return string(v.Heap.Kind)
	}
	return "value"
}

func joinPath(path, field string) string {
	if path == "" {
		return field
	}
	return path + "." + field
}

// validateJSON checks value against tmpl. Returns (result, "") on success;
// on mismatch, lenient mode substitutes tmpl and strict mode returns a
// path-qualified error message.
func (vm *VM) validateJSON(value, tmpl Value, path string, lenient bool) (Value, string) {
	mismatch := func(want string) (Value, string) {
		if lenient {
			return tmpl, ""
		}
		at := path
		if at == "" {
			at = "value"
		}
		return tmpl, fmt.Sprintf("%s: expected %s, got %s", at, want, jsonTypeName(value))
	}

	switch tmpl.Tag {
	case TagINT:
		if value.Tag == TagINT {
			return value, ""
		}
		// Many encoders write whole numbers as 5.0.
		if f := value.RatVal; value.Tag == TagRAT && f == math.Trunc(f) && f >= -(1<<63) && f < 1<<63 {
			return ValInt(int(f)), ""
		}
		return mismatch("Int")
	case TagRAT:
		if value.Tag == TagRAT {
			return value, ""
		}
		if value.Tag == TagINT {
			return ValRat(float64(value.IntVal)), ""
		}
		return mismatch("Rat")
	case TagBOOL:
		if value.Tag == TagBOOL {
			return value, ""
		}
		return mismatch("Bool")
	case TagSTR:
		if value.Tag == TagSTR {
			return value, ""
		}
		return mismatch("Str")
	case TagUNIT:
		if value.Tag == TagUNIT {
			return value, ""
		}
		return mismatch("null")
	case TagHEAP:
		switch tmpl.Heap.Kind {
		case KindRecord:
			if value.Tag != TagHEAP || value.Heap.Kind != KindRecord {
				return mismatch("record")
			}
			fields := make(map[string]Value, len(tmpl.Heap.FieldOrder))
			order := make([]string, len(tmpl.Heap.FieldOrder))
			copy(order, tmpl.Heap.FieldOrder)
			for _, k := range tmpl.Heap.FieldOrder {
				ft := tmpl.Heap.Fields[k]
				fv, present := value.Heap.Fields[k]
				if !present || (fv.Tag == TagUNIT && ft.Tag != TagUNIT) {
					// Optional field: Some(exemplar) template -> None when absent
					if isSomeTemplate(ft) {
						noneTag, _ := vm.findVariantTag("None")
						fields[k] = ValUnion(noneTag, nil)
						continue
					}
					if lenient {
						fields[k] = ft
						continue
					}
					return tmpl, fmt.Sprintf("%s: missing", joinPath(path, k))
				}
				out, msg := vm.validateJSON(fv, ft, joinPath(path, k), lenient)
				if msg != "" {
					return tmpl, msg
				}
				fields[k] = out
			}
			return ValRecord(fields, order), ""
		case KindList:
			if value.Tag != TagHEAP || value.Heap.Kind != KindList {
				return mismatch("list")
			}
			if len(tmpl.Heap.Items) == 0 {
				return value, ""
			}
			elemTmpl := tmpl.Heap.Items[0]
			items := make([]Value, len(value.Heap.Items))
			for i, el := range value.Heap.Items {
				out, msg := vm.validateJSON(el, elemTmpl, fmt.Sprintf("%s[%d]", path, i), lenient)
				if msg != "" {
					return tmpl, msg
				}
				items[i] = out
			}
			return ValList(items), ""
		case KindDict:
			// An object with any keys. The first value is the exemplar for
			// all of them; an empty dict takes any value.
			if value.Tag == TagHEAP && value.Heap.Kind == KindDict {
				value = ValRecord(value.Heap.Dict.fields())
			}
			if value.Tag != TagHEAP || value.Heap.Kind != KindRecord {
				return mismatch("record")
			}
			exemplar := tmpl.Heap.Dict.entries()
			intKeys := len(exemplar) > 0 && !exemplar[0].key.isStr
			out := &Dict{}
			for _, k := range value.Heap.FieldOrder {
				v, key := value.Heap.Fields[k], dictKey{str: k, isStr: true}
				if intKeys {
					n, err := strconv.Atoi(k)
					if err != nil {
						if lenient {
							continue
						}
						return tmpl, fmt.Sprintf("%s: the key is not an Int", joinPath(path, k))
					}
					key = dictKey{num: n}
				}
				if len(exemplar) > 0 {
					var msg string
					if v, msg = vm.validateJSON(v, exemplar[0].value, joinPath(path, k), lenient); msg != "" {
						return tmpl, msg
					}
				}
				out = out.set(key, v)
			}
			return ValDict(out), ""
		case KindUnion:
			// Some(exemplar) marks an optional value: null -> None,
			// anything else validates against the exemplar.
			if isSomeTemplate(tmpl) {
				someTag, _ := vm.findVariantTag("Some")
				noneTag, _ := vm.findVariantTag("None")
				inner := value
				if value.Tag == TagUNIT {
					return ValUnion(noneTag, nil), ""
				}
				if value.Tag == TagHEAP && value.Heap.Kind == KindUnion {
					name := ""
					if len(activeVariantNames) > value.Heap.VariantTag {
						name = activeVariantNames[value.Heap.VariantTag]
					}
					if name == "None" {
						return ValUnion(noneTag, nil), ""
					}
					if name == "Some" && len(value.Heap.UFields) == 1 {
						inner = value.Heap.UFields[0]
					}
				}
				out, msg := vm.validateJSON(inner, tmpl.Heap.UFields[0], path, lenient)
				if msg != "" {
					return tmpl, msg
				}
				return ValUnion(someTag, []Value{out}), ""
			}
			return tmpl, fmt.Sprintf("%s: unsupported template %s (optional fields use Some(exemplar))", joinPath(path, ""), jsonTypeName(tmpl))
		}
		return tmpl, fmt.Sprintf("%s: unsupported template type %s", joinPath(path, ""), jsonTypeName(tmpl))
	}
	return tmpl, fmt.Sprintf("%s: unsupported template type %s", joinPath(path, ""), jsonTypeName(tmpl))
}

func isSomeTemplate(v Value) bool {
	if v.Tag != TagHEAP || v.Heap.Kind != KindUnion || len(v.Heap.UFields) != 1 {
		return false
	}
	return len(activeVariantNames) > v.Heap.VariantTag && activeVariantNames[v.Heap.VariantTag] == "Some"
}

// ── Helpers for JSON conversion ──

// orderedObject is a JSON object that keeps the order of its fields.
type orderedObject []objectField

type objectField struct {
	name  string
	value interface{}
}

func (o orderedObject) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, f := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		name, err := encodeJSON(f.name)
		if err != nil {
			return nil, err
		}
		value, err := encodeJSON(f.value)
		if err != nil {
			return nil, err
		}
		b.Write(name)
		b.WriteByte(':')
		b.Write(value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// jsonRat is a Rat in JSON: a decimal also when it is whole.
type jsonRat float64

func (r jsonRat) MarshalJSON() ([]byte, error) {
	if f := float64(r); math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, fmt.Errorf("%v is not a JSON number", f)
	}
	return []byte(ratToString(float64(r))), nil
}

// encodeJSON is json.Marshal, but leaves <, > and & as they are.
func encodeJSON(v interface{}) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

func valueToGo(v Value) interface{} {
	switch v.Tag {
	case TagINT:
		return v.IntVal
	case TagRAT:
		return jsonRat(v.RatVal)
	case TagBOOL:
		return v.BoolVal
	case TagSTR:
		return v.StrVal
	case TagUNIT:
		return nil
	case TagHEAP:
		switch v.Heap.Kind {
		case KindList:
			items := make([]interface{}, len(v.Heap.Items))
			for i, el := range v.Heap.Items {
				items[i] = valueToGo(el)
			}
			return items
		case KindTuple:
			items := make([]interface{}, len(v.Heap.Items))
			for i, el := range v.Heap.Items {
				items[i] = valueToGo(el)
			}
			return items
		case KindRecord:
			obj := make(map[string]interface{})
			for k, val := range v.Heap.Fields {
				obj[k] = valueToGo(val)
			}
			return obj
		case KindDict:
			obj := make(orderedObject, 0, v.Heap.Dict.len)
			for _, e := range v.Heap.Dict.entries() {
				obj = append(obj, objectField{ValueToString(e.key.toValue()), valueToGo(e.value)})
			}
			return obj
		case KindUnion:
			if len(activeVariantNames) > v.Heap.VariantTag {
				name := activeVariantNames[v.Heap.VariantTag]
				if name == "None" && len(v.Heap.UFields) == 0 {
					return nil
				}
				if name == "Some" && len(v.Heap.UFields) == 1 {
					return valueToGo(v.Heap.UFields[0])
				}
			}
			return ValueToString(v)
		}
	}
	return nil
}

// ValueToJSON renders a runtime value as a JSON document using the same
// mapping as json.enc (Some unwraps, None is null, other variants render
// as display strings). ok is false when the value has no clean JSON form
// (closures, channels, iterators, ...) — callers should fall back to
// ValueToString.
func ValueToJSON(v Value) (string, bool) {
	if !jsonRenderable(v) {
		return "", false
	}
	data, err := encodeJSON(valueToGo(v))
	if err != nil {
		return "", false
	}
	return string(data), true
}

// jsonRenderable reports whether a value (recursively) consists only of
// data that valueToGo maps to real JSON, rather than the nil it returns
// for opaque runtime values.
func jsonRenderable(v Value) bool {
	switch v.Tag {
	case TagINT, TagRAT, TagBOOL, TagSTR, TagUNIT:
		return true
	case TagHEAP:
		switch v.Heap.Kind {
		case KindList, KindTuple:
			for _, el := range v.Heap.Items {
				if !jsonRenderable(el) {
					return false
				}
			}
			return true
		case KindDict:
			for _, e := range v.Heap.Dict.entries() {
				if !jsonRenderable(e.value) {
					return false
				}
			}
			return true
		case KindRecord:
			for _, f := range v.Heap.Fields {
				if !jsonRenderable(f) {
					return false
				}
			}
			return true
		case KindUnion:
			for _, f := range v.Heap.UFields {
				if !jsonRenderable(f) {
					return false
				}
			}
			return true
		}
	}
	return false
}

func goToValue(v interface{}) (Value, error) {
	switch val := v.(type) {
	case nil:
		return ValUnit(), nil
	case json.Number:
		return jsonNumber(val)
	case bool:
		return ValBool(val), nil
	case string:
		return ValStr(val), nil
	case []interface{}:
		items := make([]Value, len(val))
		for i, el := range val {
			var err error
			if items[i], err = goToValue(el); err != nil {
				return Value{}, err
			}
		}
		return ValList(items), nil
	case map[string]interface{}:
		fields := make(map[string]Value, len(val))
		for k, el := range val {
			field, err := goToValue(el)
			if err != nil {
				return Value{}, err
			}
			fields[k] = field
		}
		return ValRecord(fields, sortedKeys(fields)), nil
	}
	return Value{}, fmt.Errorf("unexpected decoded type %T", v)
}

var jsonBuiltins = map[string]NativeFunc{
	"json.del": func(vm *VM, args []Value) (Value, error) {
		obj := args[0]
		key, err := vm.strArg("json.del", args[1])
		if err != nil {
			return Value{}, err
		}
		if obj.Tag != TagHEAP || obj.Heap.Kind != KindRecord {
			return Value{}, vm.trap("E901", "json.del: expected record")
		}
		fields := maps.Clone(obj.Heap.Fields)
		delete(fields, key)
		order := slices.DeleteFunc(slices.Clone(obj.Heap.FieldOrder), func(k string) bool { return k == key })
		return ValRecord(fields, order), nil
	},
	"json.type": func(vm *VM, args []Value) (Value, error) {
		switch v := args[0]; v.Tag {
		case TagUNIT:
			return ValStr("null"), nil
		case TagBOOL:
			return ValStr("bool"), nil
		case TagINT, TagRAT:
			return ValStr("number"), nil
		case TagSTR:
			return ValStr("string"), nil
		case TagHEAP:
			switch v.Heap.Kind {
			case KindRecord, KindDict:
				return ValStr("object"), nil
			case KindList, KindTuple:
				return ValStr("array"), nil
			}
		}
		return Value{}, vm.trap("E901", "json.type: not a JSON value: "+vm.runtimeTypeTag(args[0]))
	},
	"json.pretty": func(vm *VM, args []Value) (Value, error) {
		data, err := encodeJSON(valueToGo(args[0]))
		if err != nil {
			return Value{}, vm.trap("E901", fmt.Sprintf("json.pretty: %v", err))
		}
		var indented bytes.Buffer
		if err := json.Indent(&indented, data, "", "  "); err != nil {
			return Value{}, vm.trap("E901", fmt.Sprintf("json.pretty: %v", err))
		}
		return ValStr(indented.String()), nil
	},
}
