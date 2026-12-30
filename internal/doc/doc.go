// Package doc implements queryable documentation for builtins and user-defined
// functions. It supports name search, type-directed search (T -> U patterns),
// and detailed show.
package doc

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/checker"
)

// DocEntry is a single searchable documentation entry.
type DocEntry struct {
	Name        string
	Kind        string // "builtin", "function", "type", "effect"
	Signature   string
	Type        checker.Type
	Description string
	Params      []ParamDoc // nil for builtins
	ReturnType  string     // empty for builtins
	Effects     []string   // effect names
	Pub         *bool      // nil for builtins
	File        string     // source file path
}

// ParamDoc is a documented parameter.
type ParamDoc struct {
	Name string
	Type string
}

// ── Show types for display ──

// ShowType converts a checker.Type to a human-readable string.
func ShowType(t checker.Type) string {
	switch t := t.(type) {
	case checker.TPrimitive:
		if t.Name == "unit" {
			return "()"
		}
		return strings.ToUpper(t.Name[:1]) + t.Name[1:]
	case checker.TFn:
		effs := ""
		if len(t.Effects) > 0 {
			names := make([]string, len(t.Effects))
			for i, e := range t.Effects {
				switch e := e.(type) {
				case checker.ENamed:
					names[i] = e.Name
				case checker.EExn:
					names[i] = "exn[" + ShowType(e.Raised) + "]"
				case checker.EVar:
					names[i] = fmt.Sprintf("e%d", e.ID)
				}
			}
			effs = " <" + strings.Join(names, ", ") + ">"
		}
		paramStr := ShowType(t.Param)
		if _, ok := t.Param.(checker.TFn); ok {
			paramStr = "(" + paramStr + ")"
		}
		return paramStr + " ->" + effs + " " + ShowType(t.Result)
	case checker.TList:
		return "[" + ShowType(t.Element) + "]"
	case checker.TTuple:
		elems := make([]string, len(t.Elements))
		for i, e := range t.Elements {
			elems[i] = ShowType(e)
		}
		return "(" + strings.Join(elems, ", ") + ")"
	case checker.TRecord:
		fields := make([]string, len(t.Fields))
		for i, f := range t.Fields {
			fields[i] = f.Name + ": " + ShowType(f.Type)
		}
		return "{" + strings.Join(fields, ", ") + "}"
	case checker.TVariant:
		names := make([]string, len(t.Variants))
		for i, v := range t.Variants {
			names[i] = v.Name
		}
		return strings.Join(names, " | ")
	case checker.TVar:
		return fmt.Sprintf("t%d", t.ID)
	case checker.TGeneric:
		if t.Name == "?" {
			return "Any"
		}
		if len(t.Args) > 0 {
			args := make([]string, len(t.Args))
			for i, a := range t.Args {
				args[i] = ShowType(a)
			}
			return t.Name + "<" + strings.Join(args, ", ") + ">"
		}
		return t.Name
	}
	return "?"
}

// ShowTypeExpr converts an AST type expression to a string.
func ShowTypeExpr(te ast.TypeExpr) string {
	switch te := te.(type) {
	case ast.TypeName:
		return te.Name
	case ast.TypeList:
		return "[" + ShowTypeExpr(te.Element) + "]"
	case ast.TypeTuple:
		if len(te.Elements) == 0 {
			return "()"
		}
		elems := make([]string, len(te.Elements))
		for i, e := range te.Elements {
			elems[i] = ShowTypeExpr(e)
		}
		return "(" + strings.Join(elems, ", ") + ")"
	case ast.TypeFn:
		effs := ""
		if len(te.Effects) > 0 {
			names := make([]string, len(te.Effects))
			for i, e := range te.Effects {
				names[i] = showEffect(e)
			}
			effs = " <" + strings.Join(names, ", ") + ">"
		}
		return ShowTypeExpr(te.Param) + " ->" + effs + " " + ShowTypeExpr(te.Result)
	case ast.TypeGeneric:
		args := make([]string, len(te.Args))
		for i, a := range te.Args {
			args[i] = ShowTypeExpr(a)
		}
		return te.Name + "<" + strings.Join(args, ", ") + ">"
	case ast.TypeRecord:
		fields := make([]string, len(te.Fields))
		for i, f := range te.Fields {
			fields[i] = f.Name + ": " + ShowTypeExpr(f.Type)
		}
		return "{" + strings.Join(fields, ", ") + "}"
	case ast.TypeUnion:
		return ShowTypeExpr(te.Left) + " | " + ShowTypeExpr(te.Right)
	case ast.TypeRefined:
		return ShowTypeExpr(te.Base) + "{" + te.Predicate + "}"
	case ast.TypeBorrow:
		return "&" + ShowTypeExpr(te.Inner)
	}
	return "?"
}

func showEffect(e ast.EffectRef) string {
	if e.Raises != nil {
		return e.Name + "[" + ShowTypeExpr(e.Raises) + "]"
	}
	if len(e.Args) > 0 {
		args := make([]string, len(e.Args))
		for i, a := range e.Args {
			args[i] = ShowTypeExpr(a)
		}
		return e.Name + "<" + strings.Join(args, ", ") + ">"
	}
	return e.Name
}

// SigToString converts a TypeSig to a human-readable string.
func SigToString(sig ast.TypeSig) string {
	params := make([]string, len(sig.Params))
	for i, p := range sig.Params {
		params[i] = ShowTypeExpr(p.Type)
	}
	effs := ""
	if len(sig.Effects) > 0 {
		names := make([]string, len(sig.Effects))
		for i, e := range sig.Effects {
			names[i] = showEffect(e)
		}
		effs = " <" + strings.Join(names, ", ") + ">"
	}
	return "(" + strings.Join(params, ", ") + ") ->" + effs + " " + ShowTypeExpr(sig.ReturnType)
}

// ── Builtin registry ──

// BuiltinEntry is a builtin function with its type and description.
type BuiltinEntry struct {
	Name        string
	Type        checker.Type
	Description string
}

// builtinRegistry returns the list of builtin entries (mirrors the TS BUILTIN_REGISTRY).
func builtinRegistry() []BuiltinEntry {
	tInt := checker.TInt
	tBool := checker.TBool
	tStr := checker.TStr
	tUnit := checker.TUnit
	tAny := checker.TAny
	tAnyList := checker.NewTList(tAny)

	fn := checker.NewTFn

	return []BuiltinEntry{
		// Arithmetic
		{"add", fn(tInt, fn(tInt, tInt)), "Add two numbers"},
		{"sub", fn(tInt, fn(tInt, tInt)), "Subtract second from first"},
		{"mul", fn(tInt, fn(tInt, tInt)), "Multiply two numbers"},
		{"div", fn(tInt, fn(tInt, tInt)), "Integer division"},
		{"mod", fn(tInt, fn(tInt, tInt)), "Modulo (remainder)"},

		// Comparison
		{"eq", fn(tAny, fn(tAny, tBool)), "Structural equality"},
		{"neq", fn(tAny, fn(tAny, tBool)), "Structural inequality"},
		{"lt", fn(tInt, fn(tInt, tBool)), "Less than"},
		{"gt", fn(tInt, fn(tInt, tBool)), "Greater than"},
		{"lte", fn(tInt, fn(tInt, tBool)), "Less than or equal"},
		{"gte", fn(tInt, fn(tInt, tBool)), "Greater than or equal"},

		// Logic
		{"not", fn(tBool, tBool), "Boolean negation"},
		{"negate", fn(tInt, tInt), "Numeric negation"},
		{"and", fn(tBool, fn(tBool, tBool)), "Boolean AND"},
		{"or", fn(tBool, fn(tBool, tBool)), "Boolean OR"},

		// Strings
		{"str.cat", fn(tStr, fn(tStr, tStr)), "Concatenate two strings"},
		{"concat", fn(tAny, fn(tAny, tAny)), "Concatenate strings or lists (++ operator)"},
		{"show", fn(tAny, tStr), "Convert any value to its string representation"},
		{"print", fn(tStr, tUnit), "Print a string to stdout"},
		{"eprint", tAny, "Print a string to stderr"},
		{"str.fixed", tAny, "Number with a fixed count of decimals: str.fixed(2.5, 2) is 2.50"},
		{"str.b64", tAny, "Encode as base64"},
		{"str.unb64", tAny, "Decode base64, standard or URL-safe; raises if it isn't"},
		{"str.url-enc", tAny, "Escape for use in a URL query or path segment"},
		{"str.url-dec", tAny, "Undo URL escaping; raises if it is malformed"},
		{"hash.sha256", tAny, "SHA-256 of a string, in hex"},

		// Paths
		{"path.base", tAny, "Last element of a path"},
		{"path.dir", tAny, "Path without its last element"},
		{"path.ext", tAny, "File name extension with its dot, or an empty string"},
		{"path.join", tAny, "Join two paths with the system's separator"},

		// Dicts
		{"dict.new", tAny, "Empty dict; keys are Str or Int"},
		{"dict.of", tAny, "Dict from a list of (key, value) pairs; the last wins for a repeated key"},
		{"dict.get", tAny, "Value for a key, as an Option"},
		{"dict.get-or", tAny, "Value for a key, or the given one if it is missing"},
		{"dict.has", tAny, "Whether a key is there"},
		{"dict.set", tAny, "New dict with a key set; the original is unchanged"},
		{"dict.del", tAny, "New dict without a key"},
		{"dict.update", tAny, "dict.update(d, key, default, f) sets key to f of its value, or of default if it is missing"},
		{"dict.keys", tAny, "Keys, in the order they were first set"},
		{"dict.vals", tAny, "Values, in the order of their keys"},
		{"dict.pairs", tAny, "(key, value) pairs in order; a for loop over the dict gives the same"},
		{"dict.len", tAny, "Number of keys"},
		{"dict.merge", tAny, "Both dicts in one; the second wins for keys in both"},
		{"dict.map-vals", tAny, "Apply a function to every value"},
		{"dict.filter", tAny, "Keep the entries for which f(key, value) is true"},

		// List operations
		{"len", fn(tAnyList, tInt), "Length of a list"},
		{"head", fn(tAnyList, tAny), "First element of a list (errors on empty)"},
		{"tail", fn(tAnyList, tAnyList), "All elements except the first (errors on empty)"},
		{"cons", fn(tAny, fn(tAnyList, tAnyList)), "Prepend an element to a list"},
		{"cat", fn(tAnyList, fn(tAnyList, tAnyList)), "Concatenate two lists"},
		{"rev", fn(tAnyList, tAnyList), "Reverse a list"},
		{"get", fn(tAnyList, fn(tInt, tAny)), "Get element at index (errors on out of bounds)"},
		{"map", fn(tAnyList, fn(fn(tAny, tAny), tAnyList)), "Apply a function to each element"},
		{"filter", fn(tAnyList, fn(fn(tAny, tBool), tAnyList)), "Keep elements where predicate returns true"},
		{"fold", fn(tAnyList, fn(tAny, fn(fn(tAny, fn(tAny, tAny)), tAny))), "Left fold with accumulator"},
		{"flat-map", fn(tAnyList, fn(fn(tAny, tAnyList), tAnyList)), "Map each element to a list, then flatten"},
		{"range", fn(tInt, fn(tInt, tAnyList)), "Generate list of integers from start to end (inclusive)"},
		{"zip", fn(tAnyList, fn(tAnyList, tAnyList)), "Zip two lists into list of tuples"},
		{"fst", fn(tAny, tAny), "First element of a tuple"},
		{"snd", fn(tAny, tAny), "Second element of a tuple"},
		{"tuple.get", fn(tAny, fn(tInt, tAny)), "Get tuple element by index"},
		{"split", fn(tStr, fn(tStr, tAnyList)), "Split string by separator"},
		{"join", fn(tAnyList, fn(tStr, tStr)), "Join list of strings with separator"},
		{"trim", fn(tStr, tStr), "Trim whitespace from both ends of a string"},

		// Filesystem
		{"fs.read", fn(tStr, tStr), "Read file contents as string"},
		{"fs.write", fn(tStr, fn(tStr, tUnit)), "Write string to file (path, content)"},
		{"fs.exists", fn(tStr, tBool), "Check if a file or directory exists"},
		{"fs.ls", fn(tStr, checker.NewTList(tStr)), "List directory entries"},
		{"fs.mkdir", fn(tStr, tUnit), "Create directory (recursive)"},
		{"fs.append", tAny, "Add text to the end of a file (path, text), creating it if needed"},
		{"fs.mv", tAny, "Move or rename a file or directory (from, to); replaces an existing file"},
		{"fs.cp", tAny, "Copy a file, or a directory with its contents (from, to); replaces existing files"},
		{"fs.stat", tAny, "{size: Int in bytes, modified: Int in unix seconds (dt.from takes it), dir: Bool, link: Bool}. For a symbolic link, link is true and the rest describes what it points to; a link to nothing raises"},
		{"fs.walk", tAny, "Paths of all files in a directory and everything below it, in name order"},
		{"fs.rm", fn(tStr, tUnit), "Remove file or directory"},

		// JSON
		{"json.enc", fn(tAny, tStr), "Encode a value to JSON string"},
		{"json.dec", fn(tStr, tAny), "Decode JSON string to a value"},
		{"json.get", fn(tAny, fn(tStr, tAny)), "Get field from record by key, returns Option"},
		{"json.set", fn(tAny, fn(tStr, fn(tAny, tAny))), "Set field on record (record, key, value)"},
		{"json.keys", fn(tAny, checker.NewTList(tStr)), "Get list of keys from a record"},
		{"json.del", tAny, "Copy of a record without a field"},
		{"json.type", tAny, "Kind of a decoded value: object, array, string, number, bool or null"},
		{"json.pretty", tAny, "Encode a value to JSON indented by two spaces"},
		{"json.merge", fn(tAny, fn(tAny, tAny)), "Merge two records (right wins on conflict)"},
		{"json.as", fn(tAny, fn(tAny, tAny)), "Typed decode: json.as(raw, {name: \"\", age: 0}) validates against the template and returns its type; Some(x) fields optional; raises with a path on mismatch"},
		{"json.or", fn(tAny, fn(tAny, tAny)), "Lenient typed decode: missing/mismatched fields take the template's defaults; never fails"},

		// Environment
		{"env.get", fn(tStr, tAny), "Get environment variable, returns Option<Str>"},
		{"env.set", fn(tStr, fn(tStr, tUnit)), "Set environment variable (key, value)"},
		{"env.has", fn(tStr, tBool), "Check if environment variable exists"},
		{"env.all", fn(tUnit, tAny), "Get all environment variables as [(Str, Str)]"},

		// Process execution
		{"proc.run", fn(tStr, fn(checker.NewTList(tStr), tAny)), "Run command with args, returns {stdout, stderr, code}"},
		{"proc.sh", fn(tStr, tStr), "Run shell command, returns stdout"},
		{"proc.exit", fn(tInt, tUnit), "End the program with an exit code, from any task (cannot be handled)"},

		// HTTP
		{"http.get", fn(tStr, tAny), "HTTP GET request, returns {status, body, headers}"},
		{"http.post", fn(tStr, fn(tStr, tAny)), "HTTP POST request (url, body), returns {status, body, headers}"},
		{"http.put", fn(tStr, fn(tStr, tAny)), "HTTP PUT request (url, body), returns {status, body, headers}"},
		{"http.del", fn(tStr, tAny), "HTTP DELETE request, returns {status, body, headers}"},
		{"http.req", tAny, "Any HTTP request: http.req({url: u, method: \"POST\", headers: [(\"Authorization\", \"Bearer x\")], body: b, timeout: 5000}); all but url are optional; returns {status, body, headers}"},
		{"http.set-timeout", fn(tInt, tUnit), "Set HTTP request timeout in milliseconds (default: 30000)"},

		// Regex
		{"rx.ok", fn(tStr, fn(tStr, tBool)), "Test if string matches regex pattern"},
		{"rx.find", fn(tStr, fn(tStr, checker.NewTList(tStr))), "Find all matches of regex pattern in string"},
		{"rx.replace", fn(tStr, fn(tStr, fn(tStr, tStr))), "Replace all regex matches (string, pattern, replacement)"},
		{"rx.split", fn(tStr, fn(tStr, checker.NewTList(tStr))), "Split string by regex pattern"},
		{"rx.groups", fn(tStr, fn(tStr, checker.NewTList(tStr))), "Capture groups of first match: [whole, g1, g2, ...], [] if no match"},
		{"rx.groups-all", fn(tStr, fn(tStr, checker.NewTList(checker.NewTList(tStr)))), "Capture groups of every match: [[whole, g1, ...], ...]"},

		// Math
		{"math.abs", fn(tInt, tInt), "Absolute value"},
		{"math.min", fn(tInt, fn(tInt, tInt)), "Minimum of two numbers"},
		{"math.max", fn(tInt, fn(tInt, tInt)), "Maximum of two numbers"},
		{"math.floor", fn(tAny, tInt), "Floor (round down to integer)"},
		{"math.ceil", fn(tAny, tInt), "Ceiling (round up to integer)"},
		{"math.round", tAny, "Round to the nearest integer, halves away from zero; for decimals see str.fixed"},
		{"math.pow", tAny, "math.pow(base, exponent); an Int when both are"},
		{"rand.int", tAny, "Random integer from lo to hi, both included"},
		{"math.sqrt", fn(tAny, tAny), "Square root (returns Rat)"},

		// Assertions
		{"assert", fn(tBool, tUnit), "Stop with an error unless the condition is true (cannot be handled)"},
		{"assert-eq", fn(tAny, fn(tAny, tUnit)), "assert-eq(actual, expected): stop with an error showing both values unless they are equal"},

		// Concurrency
		{"spawn", fn(tAny, tAny), "Spawn task in parallel goroutine, returns Future"},
		{"await", fn(tAny, tAny), "Wait for Future result (raises if the task failed)"},
		{"task-group", fn(tAny, tAny), "Run a function and stop the tasks it spawned once it returns or fails; a task that fails by itself fails the group"},
		{"with-timeout", tAny, "with-timeout(ms, f): Some(result of f), or None when it takes longer than ms milliseconds; then everything started in f is stopped"},
		{"par-map", tAny, "par-map(xs, limit, f): map with at most limit calls running at once; results keep the order of xs; a raise cancels the rest"},
		{"shield", tAny, "Run a function that neither cancelling the task nor with-timeout interrupts; they take effect once it returns"},
		{"check-cancel", fn(tUnit, tUnit), "Stop here if this task was cancelled; for long computations, which otherwise only notice at the next wait"},
		{"sleep", fn(tInt, tUnit), "Sleep milliseconds (interruptible by cancellation)"},
		{"channel", fn(tInt, tAny), "Create channel with buffer n, returns (Sender, Receiver); channel(0) = rendezvous (send blocks until recv)"},
		{"send", fn(tAny, fn(tAny, tUnit)), "Send value (blocks when buffer full; raises \"channel closed\")"},
		{"recv", fn(tAny, tAny), "Blocking receive (raises \"channel closed\" when closed and drained)"},
		{"try-recv", fn(tAny, tAny), "Non-blocking receive, returns Option"},
		{"recv-opt", fn(tAny, tAny), "Blocking receive returning Option: Some(v), or None once closed — idiomatic drain loop"},
		{"iter-recv", fn(tAny, tAny), "Channel receiver as lazy iterator; receivers also work directly in for-in and iter.*"},
		{"select-wait", fn(tAny, tAny), "Block until first ready arm: list of (Receiver|Future|Int-timeout-ms, handler) tuples"},
		{"close-sender", fn(tAny, tUnit), "Close channel from sender side (wakes blocked ops)"},
		{"close-receiver", fn(tAny, tUnit), "Close channel from receiver side"},

		{"is-cancelled", fn(tUnit, tBool), "Whether this task was told to stop, for work that ends itself tidily"},
		{"task-yield", fn(tUnit, tUnit), "Let other tasks run; stops here if this task was cancelled"},

		// Shared state
		{"ref-new", tAny, "Create a mutable cell holding a value; tasks can share it"},
		{"ref-read", tAny, "The value in a Ref"},
		{"ref-write", tAny, "Put a value in a Ref"},
		{"ref-modify", tAny, "ref-modify(ref, f): replace the value by f(value) and return the new one; safe when several tasks do it at once"},
		{"ref-swap", tAny, "Put a value in a Ref and return the one it replaces"},
		{"ref-cas", tAny, "ref-cas(ref, expected, new): replace the value only if it equals expected; returns (replaced, value found)"},
		{"ref-close", tAny, "Close a Ref; using it afterwards is an error"},

		// Errors
		{"raise", tAny, "Stop with an error, a Str or a value of your own type; handle { ... } { return x -> x, raise e resume _ -> ... } catches it"},

		// Constructors
		{"Some", tAny, "An Option with a value; match it with Some(x) and None"},
		{"None", tAny, "An Option without a value"},
		{"Ok", tAny, "A successful Result; match it with Ok(x) and Err(e)"},
		{"Err", tAny, "A failed Result"},
		{"Lt", tAny, "The Ordering of a smaller first value, from cmp"},
		{"Eq_", tAny, "The Ordering of equal values, from cmp"},
		{"Gt", tAny, "The Ordering of a larger first value, from cmp"},

		// Interface methods
		{"cmp", tAny, "Compare two values: Lt, Eq_ or Gt; a type can define its own with impl Ord"},
		{"clone", tAny, "A copy of a value, also of an affine one whose type derives Clone"},
		{"default", tAny, "The default value of a type with impl Default"},
		{"into", tAny, "Convert a value to another type, through impl Into or From"},
		{"from", tAny, "from(value): convert to the type whose impl From takes it"},

		// Iterators; see iter.* for what to do with them
		{"iter-of", tAny, "A lazy iterator over a list"},
		{"iter-range", tAny, "iter-range(from, to): a lazy iterator over the integers up to and including to"},
		{"iter-new", tAny, "iter-new(next, close): an iterator that calls next(iterator) for an Option until it is None, and close() at the end"},
		{"iter-next", tAny, "The next value of an iterator; raises at the end"},
		{"next", tAny, "The next value of an iterator; raises at the end"},
		{"iter-close", tAny, "Close an iterator early, with its file or program"},
		{"collect", tAny, "All values of an iterator as a list"},
		{"drain", tAny, "Read an iterator to its end, for its effects"},

		// Streaming I/O
		{"fs.stream-lines", fn(tStr, tAny), "Stream file lines as lazy iterator"},
		{"http.stream-lines", fn(tStr, tAny), "Stream HTTP response lines as lazy iterator"},
		{"proc.stream", fn(tStr, tAny), "Stream process stdout lines as lazy iterator"},
		{"io.stdin-lines", fn(tUnit, tAny), "Stream stdin lines as lazy iterator"},

		// String operations
		{"str.join", tAny, "str.join(xs, sep): the strings in a row with sep between them; also called join"},
		{"str.split", tAny, "str.split(s, sep): the parts of s between separators; also called split"},
		{"str.trim", tAny, "Without the white space at both ends; also called trim"},
		{"str.get", fn(tStr, fn(tInt, tStr)), "Get character at index"},
		{"str.slc", fn(tStr, fn(tInt, fn(tInt, tStr))), "Substring from start to end index"},
		{"str.has", fn(tStr, fn(tStr, tBool)), "Check if string contains substring"},
		{"str.idx", fn(tStr, fn(tStr, tInt)), "First index of substring (-1 if not found)"},
		{"str.ridx", fn(tStr, fn(tStr, tInt)), "Last index of substring (-1 if not found)"},
		{"str.pfx", fn(tStr, fn(tStr, tBool)), "Check if string starts with prefix"},
		{"str.sfx", fn(tStr, fn(tStr, tBool)), "Check if string ends with suffix"},
		{"str.up", fn(tStr, tStr), "Convert to uppercase"},
		{"str.lo", fn(tStr, tStr), "Convert to lowercase"},
		{"str.rep", fn(tStr, fn(tStr, fn(tStr, tStr))), "Replace all occurrences (string, old, new)"},
		{"str.rep1", fn(tStr, fn(tStr, fn(tStr, tStr))), "Replace first occurrence (string, old, new)"},
		{"str.pad", fn(tStr, fn(tInt, fn(tStr, tStr))), "Pad right to width with char"},
		{"str.lpad", fn(tStr, fn(tInt, fn(tStr, tStr))), "Pad left to width with char"},
		{"str.rev", fn(tStr, tStr), "Reverse string"},
		{"str.lines", fn(tStr, tAnyList), "Split into lines; a newline at the end starts no further line, so \"a\\nb\\n\" gives [\"a\", \"b\"] and \"\" gives []"},
		{"str.words", fn(tStr, tAnyList), "Split into words (whitespace-separated)"},
		{"str.chars", fn(tStr, tAnyList), "Split into individual characters"},
		{"str.int", fn(tStr, tAny), "Parse integer, returns Option<Int>"},
		{"str.rat", fn(tStr, tAny), "Parse float, returns Option<Rat>"},
		{"str.len", fn(tStr, tInt), "String length in characters"},
		{"str.chr", fn(tInt, tStr), "Character from Unicode code point (27 -> escape)"},
		{"str.ord", fn(tStr, tInt), "Unicode code point of first character"},

		// HTTP Server
		{"srv.new", fn(tUnit, tAny), "Create empty route table: srv.new() |> srv.get(\"/users/:id\", fn(req) => srv.json(200, {id: req.params.id})) |> srv.start(8080)"},
		{"srv.get", fn(tAny, fn(tStr, fn(tAny, tAny))), "Add a GET route. The handler takes {method, path, headers, body: Str, params, query} (records of Str) and returns srv.res or srv.json; requests run at the same time"},
		{"srv.post", fn(tAny, fn(tStr, fn(tAny, tAny))), "Add POST route handler"},
		{"srv.put", fn(tAny, fn(tStr, fn(tAny, tAny))), "Add PUT route handler"},
		{"srv.del", fn(tAny, fn(tStr, fn(tAny, tAny))), "Add DELETE route handler"},
		{"srv.start", fn(tAny, fn(tInt, tAny)), "Start the server and return at once. When main ends, clank run keeps serving until srv.stop, proc.exit or Ctrl-C; clank test and clank eval stop the server"},
		{"srv.stop", fn(tAny, tUnit), "Stop the HTTP server; requests being answered get up to two seconds to finish. A handler may call it"},
		{"srv.res", fn(tInt, fn(tStr, tAny)), "Create response: status body"},
		{"srv.json", fn(tInt, fn(tAny, tAny)), "Create JSON response: status json"},
		{"srv.hdr", fn(tAny, fn(tStr, fn(tStr, tAny))), "Add header to response"},
		{"srv.mw", fn(tAny, fn(tAny, tAny)), "Add middleware to route table"},

		// DateTime
		{"dt.now", fn(tUnit, tAny), "Current datetime UTC as record"},
		{"dt.unix", fn(tUnit, tInt), "Current unix timestamp (seconds)"},
		{"dt.unix-ms", fn(tUnit, tInt), "Current unix timestamp (milliseconds) — use for measuring elapsed time"},
		{"dt.from", fn(tInt, tAny), "Datetime record from unix timestamp"},
		{"dt.to", fn(tAny, tInt), "Datetime record to unix timestamp"},
		{"dt.parse", fn(tStr, fn(tStr, tAny)), "Parse with a format as for dt.fmt; the result is in UTC: dt.parse(\"2024-02-29\", \"YYYY-MM-DD\")"},
		{"dt.fmt", fn(tAny, fn(tStr, tStr)), "Format: YYYY MM DD HH mm ss, or %Y %m %d %H %M %S (also %y %b %B %a %A %j %I %p %z %Z)"},
		{"dt.add", fn(tAny, fn(tInt, tAny)), "Add milliseconds to datetime"},
		{"dt.sub", fn(tAny, fn(tAny, tInt)), "Difference between datetimes in ms"},
		{"dt.tz", fn(tAny, fn(tStr, tAny)), "Convert datetime to timezone"},
		{"dt.iso", fn(tAny, tStr), "Format as ISO 8601"},
		{"dt.ms", fn(tInt, tInt), "Milliseconds to duration"},
		{"dt.sec", fn(tInt, tInt), "Seconds to duration (ms)"},
		{"dt.min", fn(tInt, tInt), "Minutes to duration (ms)"},
		{"dt.hr", fn(tInt, tInt), "Hours to duration (ms)"},
		{"dt.day", fn(tInt, tInt), "Days to duration (ms)"},

		// CSV
		{"csv.dec", fn(tStr, tAny), "Parse CSV string to [[Str]]"},
		{"csv.enc", fn(tAny, tStr), "Encode [[Str]] to CSV string"},
		{"csv.decf", fn(tStr, tAny), "Parse CSV file to [[Str]]"},
		{"csv.encf", fn(tStr, fn(tAny, tUnit)), "Write [[Str]] to CSV file"},
		{"csv.hdr", fn(tAny, tAny), "Extract header row"},
		{"csv.rows", fn(tAny, tAny), "Extract data rows (skip header)"},
		{"csv.maps", fn(tAny, tAny), "Rows as records keyed by header"},
		{"csv.opts", fn(tAny, fn(tStr, tAny)), "Parse with options: csv.opts({delim: \";\"}, text)"},

		// Logging
		{"log.trace", fn(tStr, tUnit), "Log at trace level"},
		{"log.debug", fn(tStr, tUnit), "Log at debug level"},
		{"log.info", fn(tStr, tUnit), "Log at info level"},
		{"log.warn", fn(tStr, tUnit), "Log at warn level"},
		{"log.error", fn(tStr, tUnit), "Log at error level"},
		{"log.level", fn(tStr, tUnit), "Set minimum log level (trace/debug/info/warn/error)"},
		{"log.ctx", fn(tStr, fn(tStr, tUnit)), "Add persistent context key-value"},
		{"log.json", fn(tBool, tUnit), "Enable/disable JSON output format (default: enabled; pass false for plain text)"},

		// CLI
		{"cli.args", fn(tUnit, checker.NewTList(tStr)), "Program arguments as [Str] (script path and runner flags excluded)"},
		{"cli.parse", fn(checker.NewTList(tAny), tAny), "cli.parse([cli.opt(\"top\", \"t\", \"How many\"), cli.switch(\"delete\", \"d\", \"Delete them\")]) reads the program's arguments; returns {cmd: Str, args: [Str] positionals, opts: record of values, flags: record of Bool}, best read with cli.get, cli.flag and cli.pos. Raises on an option that is not declared, lacks its value or is required and missing. After -- all arguments are positional"},
		{"cli.opt", fn(tStr, fn(tStr, fn(tStr, tAny))), "cli.opt(name, short, desc) declares an option with a value: --name VALUE, --name=VALUE or -short VALUE. For one without a value use cli.switch"},
		{"cli.switch", fn(tStr, fn(tStr, fn(tStr, tAny))), "cli.switch(name, short, desc) declares an option without a value, such as --delete or -d; read it with cli.flag"},
		{"cli.req", fn(tAny, tAny), "cli.req(opt) marks the option required: cli.parse raises when it is absent"},
		{"cli.def", fn(tAny, fn(tStr, tAny)), "cli.def(opt, value) sets the default used when the option is absent"},
		{"cli.get", fn(tAny, fn(tStr, tAny)), "cli.get(parsed, name) looks up an option value from cli.parse's result: Some(Str) or None"},
		{"cli.flag", fn(tAny, fn(tStr, tBool)), "cli.flag(parsed, name) is true when the switch --name was given"},
		{"cli.pos", fn(tAny, fn(tInt, tAny)), "cli.pos(parsed, i) is the i-th positional argument: Some(Str) or None"},

		// Iterator combinators
		{"iter.of", fn(tAnyList, tAny), "Create iterator from list"},
		{"iter.range", fn(tInt, fn(tInt, tAny)), "Create iterator over integer range (inclusive of end, like range)"},
		{"iter.collect", fn(tAny, tAnyList), "Collect iterator into list"},
		{"iter.map", fn(tAny, fn(fn(tAny, tAny), tAny)), "Lazily map function over iterator"},
		{"iter.filter", fn(tAny, fn(fn(tAny, tBool), tAny)), "Lazily filter iterator by predicate"},
		{"iter.take", fn(tAny, fn(tInt, tAny)), "Take first n elements"},
		{"iter.drop", fn(tAny, fn(tInt, tAny)), "Skip first n elements"},
		{"iter.fold", fn(tAny, fn(tAny, fn(fn(tAny, fn(tAny, tAny)), tAny))), "Fold iterator with accumulator"},
		{"iter.count", fn(tAny, tInt), "Count elements in iterator"},
		{"iter.sum", fn(tAny, tInt), "Sum an iterator of numbers"},
		{"iter.any", fn(tAny, fn(fn(tAny, tBool), tBool)), "Any element matches predicate"},
		{"iter.all", fn(tAny, fn(fn(tAny, tBool), tBool)), "All elements match predicate"},
		{"iter.find", fn(tAny, fn(fn(tAny, tBool), tAny)), "First match, returns Option"},
		{"iter.each", fn(tAny, fn(fn(tAny, tUnit), tUnit)), "Execute side-effect per element"},
		{"iter.drain", fn(tAny, tUnit), "Consume iterator, discard values"},
		{"iter.enumerate", fn(tAny, tAny), "Pair each element with its index"},
		{"iter.chain", fn(tAny, fn(tAny, tAny)), "Chain two iterators sequentially"},
		{"iter.zip", fn(tAny, fn(tAny, tAny)), "Zip two iterators into tuple iterator"},
		{"iter.take-while", fn(tAny, fn(fn(tAny, tBool), tAny)), "Take while predicate holds"},
		{"iter.drop-while", fn(tAny, fn(fn(tAny, tBool), tAny)), "Drop while predicate holds"},
		{"iter.flatmap", fn(tAny, fn(fn(tAny, tAnyList), tAny)), "Map then flatten"},
		{"iter.first", fn(tAny, tAny), "First element as Option"},
		{"iter.last", fn(tAny, tAny), "Last element as Option"},
		{"iter.join", fn(tAny, fn(tStr, tStr)), "Join iterator elements as string"},
		{"iter.repeat", fn(tAny, tAny), "iter.repeat(v) yields v forever — bound it with iter.take before collecting"},
		{"iter.once", fn(tAny, tAny), "Iterator yielding one value"},
		{"iter.empty", fn(tUnit, tAny), "Empty iterator"},
		{"iter.unfold", fn(tAny, fn(fn(tAny, tAny), tAny)), "Build iterator from state function"},
		{"iter.scan", fn(tAny, fn(tAny, fn(fn(tAny, fn(tAny, tAny)), tAny))), "Running fold as iterator"},
		{"iter.dedup", fn(tAny, tAny), "Remove consecutive duplicates"},
		{"iter.chunk", fn(tAny, fn(tInt, tAny)), "Group into chunks of size n"},
		{"iter.window", fn(tAny, fn(tInt, tAny)), "Sliding window of size n"},
		{"iter.intersperse", fn(tAny, fn(tAny, tAny)), "Insert separator between elements"},
		{"iter.cycle", fn(tAny, tAny), "Infinitely repeat iterator"},
		{"iter.nth", fn(tAny, fn(tInt, tAny)), "Nth element as Option"},
		{"iter.min", fn(tAny, tAny), "Minimum element as Option"},
		{"iter.max", fn(tAny, tAny), "Maximum element as Option"},
		{"iter.generate", fn(fn(tUnit, tAny), tAny), "Generate from () -> Option<A> function"},

		// Collections
		{"col.sort", fn(tAnyList, tAnyList), "Sort list (numbers or strings)"},
		{"col.sortby", fn(tAnyList, fn(fn(tAny, fn(tAny, tInt)), tAnyList)), "col.sortby(xs, fn(a, b) => Int or Ordering) sorts with a comparator (negative = a first, positive = b first) — not a key function; for key sorts return cmp-style Int from the pair"},
		{"col.uniq", fn(tAnyList, tAnyList), "Remove adjacent duplicates"},
		{"col.unzip", fn(tAnyList, tAny), "Unzip list of tuples into tuple of lists"},
		{"col.flat", fn(tAnyList, tAnyList), "Flatten one level of nesting"},
		{"col.take", fn(tAnyList, fn(tInt, tAnyList)), "First n elements"},
		{"col.drop", fn(tAnyList, fn(tInt, tAnyList)), "Drop first n elements"},
		{"col.nth", fn(tAnyList, fn(tInt, tAny)), "Element at index, returns Option"},
		{"col.find", fn(tAnyList, fn(fn(tAny, tBool), tAny)), "First match, returns Option"},
		{"col.any", fn(tAnyList, fn(fn(tAny, tBool), tBool)), "Any element matches predicate"},
		{"col.all", fn(tAnyList, fn(fn(tAny, tBool), tBool)), "All elements match predicate"},
		{"col.count", fn(tAnyList, fn(fn(tAny, tBool), tInt)), "Count elements matching predicate"},
		{"col.enum", fn(tAnyList, tAnyList), "Pairs with indices: [(0, a), (1, b), ...]"},
		{"col.chunk", fn(tAnyList, fn(tInt, tAnyList)), "Split into chunks of size n"},
		{"col.win", fn(tAnyList, fn(tInt, tAnyList)), "Sliding window of size n"},
		{"col.intersperse", fn(tAnyList, fn(tAny, tAnyList)), "Insert separator between elements"},
		{"col.rep", fn(tAny, fn(tInt, tAnyList)), "Repeat value n times"},
		{"col.sum", fn(tAnyList, tInt), "Sum of integer list"},
		{"col.prod", fn(tAnyList, tInt), "Product of integer list"},
		{"col.min", fn(tAnyList, tAny), "Minimum element"},
		{"col.max", fn(tAnyList, tAny), "Maximum element"},
		{"col.group", fn(tAnyList, fn(fn(tAny, tAny), tAnyList)), "Group by key function"},
		{"col.count-by", tAny, "How many items give each key: Dict from key to count"},
		{"col.sort-by", tAny, "Sort by a key: col.sort-by(xs, fn(x) => x.age), or a tuple of keys; stable"},
		{"col.scan", fn(tAnyList, fn(tAny, fn(fn(tAny, fn(tAny, tAny)), tAnyList))), "Running fold"},
	}
}

var typeVarPattern = regexp.MustCompile(`\b[te][0-9]+\b`)

// nameTypeVars renames the checker's numbered variables in order of
// appearance: types A, B, C and effect rows E, E2.
func nameTypeVars(sig string) string {
	names := map[string]string{}
	types, effects := 0, 0
	return typeVarPattern.ReplaceAllStringFunc(sig, func(v string) string {
		if _, ok := names[v]; !ok {
			if v[0] == 't' {
				if types == 'E'-'A' {
					types++ // E is for effects
				}
				names[v] = string(rune('A' + types))
				types++
			} else if effects++; effects == 1 {
				names[v] = "E"
			} else {
				names[v] = fmt.Sprintf("E%d", effects)
			}
		}
		return names[v]
	})
}

// GetBuiltinEntries returns doc entries for all builtins (excluding raise, exn, io).
func GetBuiltinEntries() []DocEntry {
	var entries []DocEntry
	types := checker.BuiltinTypes()
	for _, b := range builtinRegistry() {
		if t, ok := types[b.Name]; ok {
			b.Type = t
		}
		entries = append(entries, DocEntry{
			Name:        b.Name,
			Kind:        "builtin",
			Signature:   nameTypeVars(ShowType(b.Type)),
			Type:        b.Type,
			Description: b.Description,
		})
	}
	return entries
}

// ── Extract entries from a parsed program ──

func resolveTypeExprToType(te ast.TypeExpr) checker.Type {
	switch te := te.(type) {
	case ast.TypeName:
		switch te.Name {
		case "Int":
			return checker.TInt
		case "Rat":
			return checker.TRat
		case "Bool":
			return checker.TBool
		case "Str":
			return checker.TStr
		case "Unit":
			return checker.TUnit
		default:
			return checker.TGeneric{Name: te.Name}
		}
	case ast.TypeList:
		return checker.NewTList(resolveTypeExprToType(te.Element))
	case ast.TypeTuple:
		if len(te.Elements) == 0 {
			return checker.TUnit
		}
		elems := make([]checker.Type, len(te.Elements))
		for i, e := range te.Elements {
			elems[i] = resolveTypeExprToType(e)
		}
		return checker.TTuple{Elements: elems}
	case ast.TypeFn:
		effects := make([]checker.Effect, len(te.Effects))
		for i, e := range te.Effects {
			effects[i] = checker.ENamed{Name: e.Name}
		}
		return checker.NewTFn(
			resolveTypeExprToType(te.Param),
			resolveTypeExprToType(te.Result),
			effects...,
		)
	case ast.TypeGeneric:
		args := make([]checker.Type, len(te.Args))
		for i, a := range te.Args {
			args[i] = resolveTypeExprToType(a)
		}
		return checker.TGeneric{Name: te.Name, Args: args}
	case ast.TypeRecord:
		fields := make([]checker.RecordField, len(te.Fields))
		for i, f := range te.Fields {
			fields[i] = checker.RecordField{
				Name: f.Name,
				Tags: f.Tags,
				Type: resolveTypeExprToType(f.Type),
			}
		}
		return checker.TRecord{Fields: fields, RowVar: -1}
	default:
		return checker.TAny
	}
}

// ExtractProgramEntries extracts doc entries from a parsed AST program.
func ExtractProgramEntries(program ast.Program, file string) []DocEntry {
	var entries []DocEntry
	for _, tl := range program.TopLevels {
		switch tl := tl.(type) {
		case ast.TopDefinition:
			retType := resolveTypeExprToType(tl.Sig.ReturnType)
			var fnType checker.Type
			if len(tl.Sig.Params) == 0 {
				fnType = checker.NewTFn(checker.TUnit, retType)
			} else {
				fnType = retType
				for i := len(tl.Sig.Params) - 1; i >= 0; i-- {
					fnType = checker.NewTFn(resolveTypeExprToType(tl.Sig.Params[i].Type), fnType)
				}
			}
			params := make([]ParamDoc, len(tl.Sig.Params))
			for i, p := range tl.Sig.Params {
				params[i] = ParamDoc{Name: p.Name, Type: ShowTypeExpr(p.Type)}
			}
			effects := make([]string, len(tl.Sig.Effects))
			for i, e := range tl.Sig.Effects {
				effects[i] = showEffect(e)
			}
			pub := tl.Pub
			entries = append(entries, DocEntry{
				Name:        tl.Name,
				Kind:        "function",
				Signature:   SigToString(tl.Sig),
				Type:        fnType,
				Description: "User-defined function",
				Params:      params,
				ReturnType:  ShowTypeExpr(tl.Sig.ReturnType),
				Effects:     effects,
				Pub:         &pub,
				File:        file,
			})
		case ast.TopTypeDecl:
			sig := "type " + tl.Name
			if len(tl.TypeParams) > 0 {
				sig += "<" + strings.Join(tl.TypeParams, ", ") + ">"
			}
			variants := make([]string, len(tl.Variants))
			for i, v := range tl.Variants {
				if len(v.Fields) > 0 {
					fields := make([]string, len(v.Fields))
					for j, f := range v.Fields {
						fields[j] = ShowTypeExpr(f)
					}
					variants[i] = v.Name + "(" + strings.Join(fields, ", ") + ")"
				} else {
					variants[i] = v.Name
				}
			}
			if tl.Record != nil {
				variants = []string{ShowTypeExpr(tl.Record)}
			}
			sig += " = " + strings.Join(variants, " | ")
			pub := tl.Pub
			entries = append(entries, DocEntry{
				Name:        tl.Name,
				Kind:        "type",
				Signature:   sig,
				Type:        checker.TGeneric{Name: tl.Name},
				Description: "User-defined type",
				Pub:         &pub,
				File:        file,
			})
		case ast.TopEffectDecl:
			ops := make([]string, len(tl.Ops))
			for i, op := range tl.Ops {
				ops[i] = op.Name + ": " + SigToString(op.Sig)
			}
			sig := "effect " + tl.Name + " { " + strings.Join(ops, "; ") + " }"
			pub := tl.Pub
			entries = append(entries, DocEntry{
				Name:        tl.Name,
				Kind:        "effect",
				Signature:   sig,
				Type:        checker.TGeneric{Name: "effect"},
				Description: "User-defined effect",
				Pub:         &pub,
				File:        file,
			})
		}
	}
	return entries
}

// ── Type pattern matching ──

var singleLetter = regexp.MustCompile(`^[A-Za-z]$`)
var namedTypeRe = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)

// ParseTypePattern parses a simple type pattern like "Int -> Bool".
// Single letters are treated as type variables (match anything).
func ParseTypePattern(pattern string) checker.Type {
	trimmed := strings.TrimSpace(pattern)
	if trimmed == "" {
		return nil
	}

	// Arrow type: split on ->
	if idx := findTopLevelArrow(trimmed); idx != -1 {
		left := ParseTypePattern(trimmed[:idx])
		right := ParseTypePattern(trimmed[idx+2:])
		if left == nil || right == nil {
			return nil
		}
		return checker.NewTFn(left, right)
	}

	// List type: [T]
	if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
		inner := ParseTypePattern(trimmed[1 : len(trimmed)-1])
		if inner == nil {
			return nil
		}
		return checker.NewTList(inner)
	}

	// Parenthesized type
	if strings.HasPrefix(trimmed, "(") && strings.HasSuffix(trimmed, ")") {
		return ParseTypePattern(trimmed[1 : len(trimmed)-1])
	}

	// Primitive names
	switch trimmed {
	case "Int":
		return checker.TInt
	case "Rat":
		return checker.TRat
	case "Bool":
		return checker.TBool
	case "Str":
		return checker.TStr
	case "Unit", "()":
		return checker.TUnit
	}

	// Single letter = type variable (wildcard)
	if singleLetter.MatchString(trimmed) {
		return checker.TAny
	}

	// Named type
	if namedTypeRe.MatchString(trimmed) {
		return checker.TGeneric{Name: trimmed}
	}

	return nil
}

func findTopLevelArrow(s string) int {
	depth := 0
	for i := 0; i < len(s)-1; i++ {
		ch := s[i]
		if ch == '(' || ch == '[' {
			depth++
		} else if ch == ')' || ch == ']' {
			depth--
		} else if depth == 0 && ch == '-' && s[i+1] == '>' {
			return i
		}
	}
	return -1
}

// typeMatchesPattern checks if a type matches a pattern.
func typeMatchesPattern(ty, pattern checker.Type) bool {
	// Pattern is a wildcard
	if g, ok := pattern.(checker.TGeneric); ok && g.Name == "?" {
		return true
	}

	switch p := pattern.(type) {
	case checker.TFn:
		if t, ok := ty.(checker.TFn); ok {
			if typeMatchesPattern(t.Param, p.Param) && typeMatchesPattern(t.Result, p.Result) {
				return true
			}
			// Also try matching the result part for curried functions
			return typeMatchesPattern(t.Result, pattern)
		}
	case checker.TList:
		if t, ok := ty.(checker.TList); ok {
			return typeMatchesPattern(t.Element, p.Element)
		}
	case checker.TPrimitive:
		if t, ok := ty.(checker.TPrimitive); ok {
			return p.Name == t.Name
		}
	case checker.TGeneric:
		if t, ok := ty.(checker.TGeneric); ok {
			return p.Name == t.Name
		}
	}

	return false
}

// typeMatchesPatternDeep also tries matching against sub-arrows of curried functions.
func typeMatchesPatternDeep(ty, pattern checker.Type) bool {
	if typeMatchesPattern(ty, pattern) {
		return true
	}
	if t, ok := ty.(checker.TFn); ok {
		return typeMatchesPatternDeep(t.Result, pattern)
	}
	return false
}

// ── Search ──

// SearchEntries filters entries by query. If query contains "->", does
// type-directed search; otherwise it looks for the text in names, then in
// descriptions, whatever the case.
func SearchEntries(entries []DocEntry, query string) []DocEntry {
	if strings.Contains(query, "->") {
		pattern := ParseTypePattern(query)
		if pattern != nil {
			var results []DocEntry
			for _, e := range entries {
				if typeMatchesPatternDeep(e.Type, pattern) {
					results = append(results, e)
				}
			}
			return results
		}
	}

	lower := strings.ToLower(query)
	var results, described []DocEntry
	for _, e := range entries {
		if strings.Contains(strings.ToLower(e.Name), lower) {
			results = append(results, e)
		} else if strings.Contains(strings.ToLower(e.Description), lower) {
			described = append(described, e)
		}
	}
	return append(results, described...)
}

// ── Show ──

// ModuleEntries returns the builtins of a library module such as dt.
func ModuleEntries(entries []DocEntry, module string) []DocEntry {
	var results []DocEntry
	for _, e := range entries {
		if e.Kind == "builtin" && strings.HasPrefix(e.Name, module+".") {
			results = append(results, e)
		}
	}
	return results
}

// FindEntry finds an entry by exact name.
func FindEntry(entries []DocEntry, name string) *DocEntry {
	for i := range entries {
		if entries[i].Name == name {
			return &entries[i]
		}
	}
	return nil
}

// ── Format for display ──

// FormatEntryShort returns a one-line summary.
func FormatEntryShort(entry DocEntry) string {
	return fmt.Sprintf("%s: %s  [%s]", entry.Name, entry.Signature, entry.Kind)
}

// FormatEntryDetailed returns a multi-line detail view.
func FormatEntryDetailed(entry DocEntry) string {
	var b strings.Builder
	b.WriteString(entry.Name)
	b.WriteString("\n  Kind: " + entry.Kind)
	b.WriteString("\n  Signature: " + entry.Signature)
	b.WriteString("\n  Description: " + entry.Description)
	if len(entry.Params) > 0 {
		b.WriteString("\n  Parameters:")
		for _, p := range entry.Params {
			b.WriteString("\n    " + p.Name + ": " + p.Type)
		}
	}
	if entry.ReturnType != "" {
		b.WriteString("\n  Returns: " + entry.ReturnType)
	}
	if len(entry.Effects) > 0 {
		b.WriteString("\n  Effects: " + strings.Join(entry.Effects, ", "))
	}
	if entry.File != "" {
		b.WriteString("\n  File: " + entry.File)
	}
	if entry.Pub != nil {
		b.WriteString(fmt.Sprintf("\n  Public: %v", *entry.Pub))
	}
	return b.String()
}

// EntryToMap converts a DocEntry to a map for JSON serialization.
func EntryToMap(entry DocEntry) map[string]interface{} {
	m := map[string]interface{}{
		"name":        entry.Name,
		"kind":        entry.Kind,
		"signature":   entry.Signature,
		"description": entry.Description,
	}
	if len(entry.Params) > 0 {
		params := make([]map[string]string, len(entry.Params))
		for i, p := range entry.Params {
			params[i] = map[string]string{"name": p.Name, "type": p.Type}
		}
		m["params"] = params
	}
	if entry.ReturnType != "" {
		m["returnType"] = entry.ReturnType
	}
	if len(entry.Effects) > 0 {
		m["effects"] = entry.Effects
	}
	if entry.File != "" {
		m["file"] = entry.File
	}
	if entry.Pub != nil {
		m["pub"] = *entry.Pub
	}
	return m
}

// isLower checks if a rune is lowercase.
func isLower(r rune) bool {
	return unicode.IsLower(r)
}
