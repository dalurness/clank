package compiler

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/token"
)

// builtinOps maps builtin function names to direct opcode sequences.
var builtinOps = map[string][]byte{
	"add":    {OpADD}, "sub": {OpSUB}, "mul": {OpMUL}, "div": {OpDIV}, "mod": {OpMOD},
	"negate": {OpNEG},
	"eq":     {OpEQ}, "neq": {OpNEQ}, "lt": {OpLT}, "gt": {OpGT}, "lte": {OpLTE}, "gte": {OpGTE},
	"not":    {OpNOT},
	"str.cat": {OpSTR_CAT}, "concat": {OpCONCAT}, "show": {OpTO_STR}, "print": {OpIO_PRINT},
	"len":   {OpLIST_LEN}, "head": {OpLIST_HEAD}, "tail": {OpLIST_TAIL},
	"cons":  {OpLIST_CONS}, "cat": {OpLIST_CAT}, "rev": {OpLIST_REV},
	"split": {OpSTR_SPLIT}, "join": {OpSTR_JOIN}, "trim": {OpSTR_TRIM},
	"tuple.get": {OpTUPLE_GET_DYN}, "get": {OpLIST_IDX},
	"fst": {OpTUPLE_GET, 0}, "snd": {OpTUPLE_GET, 1},
	// Async
	"spawn": {OpTASK_SPAWN}, "await": {OpTASK_AWAIT},
	"task-yield": {OpTASK_YIELD}, "sleep": {OpTASK_SLEEP},
	"is-cancelled": {OpTASK_CANCEL_CHECK},
	"channel": {OpCHAN_NEW}, "send": {OpCHAN_SEND}, "recv": {OpCHAN_RECV},
	"try-recv": {OpCHAN_TRY_RECV}, "close-sender": {OpCHAN_CLOSE}, "close-receiver": {OpCHAN_CLOSE},
	"select-wait": {OpSELECT_WAIT},
	"str.split": {OpSTR_SPLIT}, "str.join": {OpSTR_JOIN}, "str.trim": {OpSTR_TRIM},
	// Iterator
	"iter-new": {OpITER_NEW}, "iter-next": {OpITER_NEXT}, "iter-close": {OpITER_CLOSE},
	// Ref
	"ref-new": {OpREF_NEW}, "ref-read": {OpREF_READ}, "ref-write": {OpREF_WRITE},
	"ref-cas": {OpREF_CAS}, "ref-modify": {OpREF_MODIFY}, "ref-close": {OpREF_CLOSE},
}

// vmBuiltins maps builtin function names to their reserved word IDs (0-259).
var vmBuiltins = map[string]int{
	"map": 1, "filter": 2, "fold": 3, "flat-map": 4, "range": 5, "zip": 6,
	"task-group": 7, "shield": 8, "check-cancel": 9,
	"cmp$Int": 230, "cmp$Rat": 231, "cmp$Str": 232,
	"show$Record": 240, "eq$Record": 241, "clone$Record": 242,
	"cmp$Record": 243, "default$Record": 244,
	"show$List": 250, "eq$List": 251, "clone$List": 252,
	"show$Tuple": 253, "eq$Tuple": 254, "clone$Tuple": 255,
	"cmp$List": 256, "cmp$Tuple": 257,
	"clone$Ref": 258, "ref-swap": 260,
	// Tier 2
	"http.get": 120, "http.post": 121, "http.put": 122, "http.del": 123,
	"http.patch": 124, "http.req": 125, "http.hdr": 126, "http.json": 127, "http.ok?": 128, "http.set-timeout": 129,
	"srv.new": 130, "srv.get": 131, "srv.post": 132, "srv.put": 133, "srv.del": 134,
	"srv.start": 135, "srv.stop": 136, "srv.res": 137, "srv.json": 138, "srv.hdr": 139, "srv.mw": 140,
	"csv.dec": 145, "csv.enc": 146, "csv.decf": 147, "csv.encf": 148,
	"csv.hdr": 149, "csv.rows": 150, "csv.maps": 151, "csv.opts": 152,
	"proc.run": 155, "proc.sh": 156, "proc.ok": 157, "proc.pipe": 158,
	"proc.bg": 159, "proc.wait": 160, "proc.kill": 161, "proc.exit": 162, "proc.pid": 163,
	"dt.now": 170, "dt.unix": 171, "dt.from": 172, "dt.to": 173,
	"dt.parse": 174, "dt.fmt": 175, "dt.add": 176, "dt.sub": 177,
	"dt.tz": 178, "dt.iso": 179, "dt.ms": 180, "dt.sec": 181,
	"dt.min": 182, "dt.hr": 183, "dt.day": 184,
	// Iterator combinators
	"iter.of": 70, "iter.range": 71, "iter.collect": 72,
	"iter.map": 73, "iter.filter": 74, "iter.take": 75,
	"iter.drop": 76, "iter.fold": 77, "iter.count": 78,
	"iter.sum": 79, "iter.any": 80, "iter.all": 81,
	"iter.find": 82, "iter.each": 83, "iter.drain": 84,
	"iter.enumerate": 85, "iter.chain": 86, "iter.zip": 87,
	"iter.take-while": 88, "iter.drop-while": 89,
	"iter.flatmap": 90, "iter.first": 91, "iter.last": 92,
	"iter.join": 93, "iter.repeat": 94, "iter.once": 95,
	"iter.empty": 96, "iter.unfold": 97, "iter.scan": 98,
	"iter.dedup": 99, "iter.chunk": 100, "iter.window": 101,
	"iter.intersperse": 102, "iter.cycle": 103,
	"iter.nth": 104, "iter.min": 105, "iter.max": 106,
	"iter.generate": 107,
	"iter-of": 70, "iter-range": 71, "iter-recv": 108,
	"collect": 72, "drain": 84, "next": 112,
	"recv-opt": 375,
	// Streaming I/O
	"fs.stream-lines": 190, "http.stream-lines": 191,
	"proc.stream": 192, "io.stdin-lines": 193,
	// Runtime-dispatched for-loop
	"__for_each": 113, "__for_filter": 114, "__for_fold": 115,
	// Filesystem
	"fs.read": 200, "fs.write": 201, "fs.exists": 202,
	"fs.ls": 203, "fs.mkdir": 204, "fs.rm": 205,
	// JSON
	"json.enc": 207, "json.dec": 208, "json.get": 209,
	"json.set": 210, "json.keys": 211, "json.merge": 212,
	"json.as": 376, "json.or": 377,
	// Environment
	"env.get": 214, "env.set": 215, "env.has": 216, "env.all": 217,
	// Regex
	"rx.ok": 220, "rx.find": 221, "rx.replace": 222, "rx.split": 223,
	"rx.groups": 372, "rx.groups-all": 373,
	"dt.unix-ms": 374,
	// Math
	"math.abs": 224, "math.min": 225, "math.max": 226,
	"math.floor": 227, "math.ceil": 228, "math.sqrt": 229,
	// CLI
	"cli.args": 300, "cli.parse": 301, "cli.opt": 302, "cli.req": 303,
	"cli.def": 304, "cli.get": 305, "cli.flag": 306, "cli.pos": 307,
	// Logging
	"log.trace": 310, "log.debug": 311, "log.info": 312, "log.warn": 313,
	"log.error": 314, "log.level": 315, "log.ctx": 316, "log.json": 317,
	// String operations
	"str.get": 350, "str.slc": 351, "str.has": 352, "str.idx": 353,
	"str.ridx": 354, "str.pfx": 355, "str.sfx": 356, "str.up": 357,
	"str.lo": 358, "str.rep": 359, "str.rep1": 360, "str.pad": 361,
	"str.lpad": 362, "str.rev": 363, "str.lines": 364, "str.words": 365,
	"str.chars": 366, "str.int": 367, "str.rat": 368, "str.len": 369,
	"str.chr": 370, "str.ord": 371,
	// Collections
	"col.sort": 321, "col.sortby": 322, "col.uniq": 323,
	"col.unzip": 325, "col.flat": 326,
	"col.take": 328, "col.drop": 329, "col.nth": 330, "col.find": 331,
	"col.any": 332, "col.all": 333, "col.count": 334, "col.enum": 335,
	"col.chunk": 336, "col.win": 337, "col.intersperse": 338, "col.rep": 339,
	"col.sum": 340, "col.prod": 341, "col.min": 342, "col.max": 343,
	"col.group": 344, "col.scan": 345,
	// Assertions
	"assert": 390, "assert-eq": 391,
	// Library functions the VM keeps in its natives table
	"dict.new": 400, "dict.of": 401, "dict.get": 402, "dict.get-or": 403,
	"dict.set": 404, "dict.del": 405, "dict.has": 406, "dict.update": 407,
	"dict.keys": 408, "dict.vals": 409, "dict.pairs": 410, "dict.len": 411,
	"dict.merge": 412, "dict.map-vals": 413, "dict.filter": 414, "col.count-by": 415,
	"col.sort-by": 416, "eprint": 417, "math.round": 418, "math.pow": 419,
	"str.fixed": 420, "rand.int": 421, "hash.sha256": 422, "str.b64": 423,
	"str.unb64": 424, "str.url-enc": 425, "str.url-dec": 426, "path.base": 427,
	"path.dir": 428, "path.ext": 429, "path.join": 430, "par-map": 431,
	"fs.append": 432, "fs.mv": 433, "fs.cp": 434, "fs.stat": 435,
	"fs.walk": 436, "json.del": 437, "json.type": 438, "json.pretty": 439,
	"show$Dict": 440, "eq$Dict": 441, "clone$Dict": 442, "cli.switch": 443,
	"with-timeout": 444,
}

// ── Code Emitter ──

type codeEmitter struct {
	code  []byte
	lines []LineEntry
}

// markLoc records that the code emitted from here on came from loc. Runs
// on the same line collapse into one entry; an entry at the current pc is
// replaced (the first sub-expression to emit code owns the offset).
func (e *codeEmitter) markLoc(loc token.Loc) {
	if loc.Line == 0 {
		return
	}
	if n := len(e.lines); n > 0 {
		last := e.lines[n-1]
		if last.Loc.Line == loc.Line && last.Loc.File == loc.File {
			return
		}
		if last.PC == len(e.code) {
			e.lines[n-1] = LineEntry{PC: last.PC, Loc: loc}
			return
		}
	}
	e.lines = append(e.lines, LineEntry{PC: len(e.code), Loc: loc})
}

func (e *codeEmitter) pos() int { return len(e.code) }

func (e *codeEmitter) emit(op byte) { e.code = append(e.code, op) }

// limit reports that val does not fit an operand of the given maximum. An
// operand must never be masked: that turns an oversized program into one
// that runs and gives wrong answers.
func (e *codeEmitter) limit(what string, val, max int) {
	e.fail("E024", fmt.Sprintf("program too large: %s is %d, the limit is %d", what, val, max))
}

// fail abandons compilation. Compile turns the panic into BytecodeModule.Err.
func (e *codeEmitter) fail(code, message string) {
	var loc token.Loc
	if n := len(e.lines); n > 0 {
		loc = e.lines[n-1].Loc
	}
	panic(&CompileError{Code: code, Message: message, Loc: loc})
}

func (e *codeEmitter) u8(what string, val int) {
	if val < 0 || val > math.MaxUint8 {
		e.limit(what, val, math.MaxUint8)
	}
	e.code = append(e.code, byte(val))
}

func (e *codeEmitter) u16(what string, val int) {
	if val < 0 || val > math.MaxUint16 {
		e.limit(what, val, math.MaxUint16)
	}
	e.code = binary.BigEndian.AppendUint16(e.code, uint16(val))
}

func (e *codeEmitter) u32(what string, val int) {
	if val < 0 || uint64(val) > math.MaxUint32 {
		e.limit(what, val, math.MaxUint32)
	}
	e.code = binary.BigEndian.AppendUint32(e.code, uint32(val))
}

// operandNames says what an opcode's operand counts, for limit errors.
var operandNames = map[byte]string{
	OpTUPLE_NEW:     "number of tuple elements",
	OpTUPLE_GET:     "tuple element index",
	OpRECORD_NEW:    "number of record fields",
	OpRECORD_REST:   "number of record pattern fields",
	OpUNION_NEW:     "number of variants declared by the program",
	OpVARIANT_FIELD: "number of variant fields",
	OpLOCAL_GET16:   "number of local variables in one function",
	OpLOCAL_SET16:   "number of local variables in one function",
	OpRECORD_GET:    "number of distinct strings and names",
	OpRECORD_SET:    "number of distinct strings and names",
	OpRECORD_HAS:    "number of distinct strings and names",
	OpCALL:          "number of functions",
	OpTAIL_CALL:     "number of functions",
	OpQUOTE:         "number of functions",
}

func operandName(op byte) string {
	if name, ok := operandNames[op]; ok {
		return name
	}
	return fmt.Sprintf("operand of opcode 0x%02X", op)
}

func (e *codeEmitter) emitU8(op byte, val int) {
	e.code = append(e.code, op)
	e.u8(operandName(op), val)
}

func (e *codeEmitter) emitU16(op byte, val int) {
	e.code = append(e.code, op)
	e.u16(operandName(op), val)
}

func (e *codeEmitter) emitU32(op byte, val int) {
	e.code = append(e.code, op)
	e.u32(operandName(op), val)
}

// emitInt pushes an Int constant with the narrowest encoding that holds it.
func (e *codeEmitter) emitInt(v int64) {
	switch {
	case v >= 0 && v <= math.MaxUint8:
		e.emitU8(OpPUSH_INT, int(v))
	case v >= 0 && v <= math.MaxUint16:
		e.emitU16(OpPUSH_INT16, int(v))
	case v >= 0 && v <= math.MaxUint32:
		e.emitU32(OpPUSH_INT32, int(v))
	default:
		e.code = append(e.code, OpPUSH_INT64)
		e.code = binary.BigEndian.AppendUint64(e.code, uint64(v))
	}
}

// emitStr pushes the string at a string table index.
func (e *codeEmitter) emitStr(idx int) {
	if idx <= math.MaxUint16 {
		e.emitU16(OpPUSH_STR, idx)
	} else {
		e.emitU32(OpPUSH_STR32, idx)
	}
}

// emitList builds a list from the top count stack values.
func (e *codeEmitter) emitList(count int) {
	if count <= math.MaxUint8 {
		e.emitU8(OpLIST_NEW, count)
	} else {
		e.emitU32(OpLIST_NEW32, count)
	}
}

func (e *codeEmitter) emitLocalGet(slot int) {
	if slot <= math.MaxUint8 {
		e.emitU8(OpLOCAL_GET, slot)
	} else {
		e.emitU16(OpLOCAL_GET16, slot)
	}
}

func (e *codeEmitter) emitLocalSet(slot int) {
	if slot <= math.MaxUint8 {
		e.emitU8(OpLOCAL_SET, slot)
	} else {
		e.emitU16(OpLOCAL_SET16, slot)
	}
}

// Jump operands are 32 bits wide, so no realistic function body can outgrow
// them; patchJump still checks.
func (e *codeEmitter) emitJumpPlaceholder(op byte) int {
	e.code = append(e.code, op)
	patch := len(e.code)
	e.code = append(e.code, 0, 0, 0, 0)
	return patch
}

func (e *codeEmitter) patchJump(patch int) {
	e.patchU32(patch, len(e.code)-patch-4)
}

func (e *codeEmitter) patchU32(at, val int) {
	if uint64(val) > math.MaxUint32 {
		e.limit("size of one function's code", val, math.MaxUint32)
	}
	binary.BigEndian.PutUint32(e.code[at:], uint32(val))
}

// ── Local Scope ──

type localScope struct {
	slots    map[string]int
	nextSlot int
}

func newLocalScope() *localScope {
	return &localScope{slots: make(map[string]int)}
}

func (s *localScope) allocate(name string) int {
	slot := s.nextSlot
	s.nextSlot++
	s.slots[name] = slot
	return slot
}

// has reports whether name is a local here.
func (s *localScope) has(name string) bool {
	_, ok := s.get(name)
	return ok
}

func (s *localScope) get(name string) (int, bool) {
	slot, ok := s.slots[name]
	return slot, ok
}

func (s *localScope) count() int { return s.nextSlot }

func (s *localScope) child() *localScope {
	c := &localScope{
		slots:    make(map[string]int, len(s.slots)),
		nextSlot: s.nextSlot,
	}
	for k, v := range s.slots {
		c.slots[k] = v
	}
	return c
}

// ── Compiler ──

type variantInfo struct {
	tag   int
	arity int
}

type deferredLambda struct {
	owner    string
	name     string
	params   []ast.Param
	body     ast.Expr
	captures []string
}

// Compiler compiles a Clank AST program into a BytecodeModule.
type Compiler struct {
	strings      []string
	stringIndex  map[string]int
	rationals    []float64
	rationalIdx  map[float64]int
	words        []BytecodeWord
	wordIDs      map[string]int
	wordParams   map[string]int // top-level word name → declared param count
	unionVariants map[string][]string // type name → its variant names
	recordTypes  map[string]bool // names that stand for a record type
	nextWordID   int
	lambdaBodies []deferredLambda
	owner        string // definition being compiled
	variantInfos map[string]variantInfo
	variantNames []string
	nextVarTag   int
	effectOps    map[string]int
	interfaceMethods     map[string]bool
	interfaceMethodParam map[string]int
	dispatchTable        map[string]map[string]int
}

// NewCompiler creates a new compiler instance.
func NewCompiler() *Compiler {
	return &Compiler{
		stringIndex:          make(map[string]int),
		rationalIdx:          make(map[float64]int),
		wordIDs:              make(map[string]int),
		wordParams:           make(map[string]int),
		unionVariants: map[string][]string{
			"Option":   {"Some", "None"},
			"Result":   {"Ok", "Err"},
			"Ordering": {"Lt", "Eq_", "Gt"},
		},
		recordTypes:          make(map[string]bool),
		nextWordID:           firstUserWordID,
		variantInfos:         make(map[string]variantInfo),
		effectOps:            make(map[string]int),
		interfaceMethods:     make(map[string]bool),
		interfaceMethodParam: make(map[string]int),
		dispatchTable:        make(map[string]map[string]int),
	}
}

func (c *Compiler) internString(s string) int {
	if idx, ok := c.stringIndex[s]; ok {
		return idx
	}
	idx := len(c.strings)
	c.strings = append(c.strings, s)
	c.stringIndex[s] = idx
	return idx
}

func (c *Compiler) internRational(r float64) int {
	if idx, ok := c.rationalIdx[r]; ok {
		return idx
	}
	idx := len(c.rationals)
	c.rationals = append(c.rationals, r)
	c.rationalIdx[r] = idx
	return idx
}

// firstUserWordID is where IDs of a program's own words start; the VM reads
// anything lower as a builtin.
const firstUserWordID = 450

func (c *Compiler) allocWordID(name string) int {
	if id, ok := c.wordIDs[name]; ok {
		return id
	}
	id := c.nextWordID
	c.nextWordID++
	c.wordIDs[name] = id
	return id
}

// Compile compiles a program into a BytecodeModule.
//
// A program that cannot be compiled faithfully yields a module with Err set,
// which the VM refuses to run.
func (c *Compiler) Compile(program *ast.Program) (mod *BytecodeModule) {
	defer func() {
		if r := recover(); r != nil {
			compileErr, ok := r.(*CompileError)
			if !ok {
				panic(r)
			}
			mod = &BytecodeModule{Err: compileErr}
		}
	}()

	// Register VM builtin word IDs
	for name, id := range vmBuiltins {
		c.wordIDs[name] = id
	}

	// Synthesize wrapper words for builtinOps so they can be used as values
	reservedIDs := make(map[int]bool)
	for _, id := range vmBuiltins {
		reservedIDs[id] = true
	}
	nextBuiltinWordID := 10
	for name, ops := range builtinOps {
		if _, exists := c.wordIDs[name]; !exists {
			for reservedIDs[nextBuiltinWordID] {
				nextBuiltinWordID++
			}
			id := nextBuiltinWordID
			nextBuiltinWordID++
			c.wordIDs[name] = id
			code := make([]byte, len(ops)+1)
			copy(code, ops)
			code[len(ops)] = OpRET
			numParams, known := builtinArity[name]
			if !known {
				numParams = -1
			}
			c.words = append(c.words, BytecodeWord{
				Name: name, WordID: id, Code: code, NumParams: numParams, IsPublic: false,
			})
		}
	}

	// Pre-register built-in effect operations
	c.effectOps["raise"] = 1

	// Register built-in Option, Ordering and Result variants. Some carries one
	// payload so Some(x) is constructible without a user Option decl.
	for _, v := range []struct {
		name  string
		arity int
	}{{"None", 0}, {"Some", 1}, {"Lt", 0}, {"Eq_", 0}, {"Gt", 0}, {"Ok", 1}, {"Err", 1}} {
		if _, exists := c.variantInfos[v.name]; !exists {
			tag := c.nextVarTag
			c.nextVarTag++
			c.variantInfos[v.name] = variantInfo{tag: tag, arity: v.arity}
			for len(c.variantNames) <= tag {
				c.variantNames = append(c.variantNames, "")
			}
			c.variantNames[tag] = v.name
		}
	}

	// Register built-in interface methods
	c.registerBuiltinImpls()

	for _, tl := range program.TopLevels {
		if t, ok := tl.(ast.TopTypeDecl); ok && t.Record != nil {
			c.recordTypes[t.Name] = true
		} else if ok {
			variants := make([]string, len(t.Variants))
			for i, v := range t.Variants {
				variants[i] = v.Name
			}
			c.unionVariants[t.Name] = variants
		}
	}

	// First pass: allocate word IDs, register variants, effect ops, etc.
	for _, tl := range program.TopLevels {
		c.firstPass(tl)
	}

	// Finalize builtin impls
	c.finalizeBuiltinImpls()

	// Second pass: compile each definition
	for _, tl := range program.TopLevels {
		c.compileTopLevel(tl)
	}

	// Process deferred lambda bodies
	c.flushLambdaBodies()

	var entryID *int
	if id, ok := c.wordIDs["main"]; ok {
		entryID = &id
	}

	return &BytecodeModule{
		Words:         c.words,
		Strings:       c.strings,
		Rationals:     c.rationals,
		VariantNames:  c.variantNames,
		EntryWordID:   entryID,
		DispatchTable: c.dispatchTable,
	}
}

func isBuiltinResult(t ast.TopTypeDecl) bool {
	return t.Name == "Result" && len(t.Variants) == 2 && t.Variants[0].Name == "Ok" && t.Variants[1].Name == "Err"
}

func (c *Compiler) firstPass(tl ast.TopLevel) {
	switch t := tl.(type) {
	case ast.TopDefinition:
		if id, ok := c.wordIDs[t.Name]; ok && id < firstUserWordID {
			// Defining a builtin's name adds a word; the builtin keeps its
			// own for operators and for the library code that relies on it.
			delete(c.wordIDs, t.Name)
		}
		c.allocWordID(t.Name)
		c.wordParams[t.Name] = len(t.Sig.Params)
	case ast.TopTypeDecl:
		for _, v := range t.Variants {
			if (v.Name == "Ok" || v.Name == "Err") && !isBuiltinResult(t) {
				// Tags decide the derived order, so a type of the program's
				// own takes none from the built-in Result.
				delete(c.variantInfos, v.Name)
			}
			if existing, ok := c.variantInfos[v.Name]; ok {
				// Reuse existing tag, update arity from user definition
				c.variantInfos[v.Name] = variantInfo{tag: existing.tag, arity: len(v.Fields)}
			} else {
				tag := c.nextVarTag
				c.nextVarTag++
				c.variantInfos[v.Name] = variantInfo{tag: tag, arity: len(v.Fields)}
				for len(c.variantNames) <= tag {
					c.variantNames = append(c.variantNames, "")
				}
				c.variantNames[tag] = v.Name
			}
		}
		if len(t.Deriving) > 0 {
			c.registerDerivedImplIDs(t.Variants, t.Deriving)
		}
	case ast.TopEffectDecl:
		for _, op := range t.Ops {
			c.effectOps[op.Name] = len(op.Sig.Params)
		}
	case ast.TopInterfaceDecl:
		for _, m := range t.Methods {
			c.interfaceMethods[m.Name] = true
			c.interfaceMethodParam[m.Name] = len(m.Sig.Params)
		}
	case ast.TopImplBlock:
		typeTag := c.typeExprToTag(t.ForType)
		for _, m := range t.Methods {
			dispatchTag := typeTag
			if t.Interface == "From" && m.Name == "from" && len(t.TypeArgs) > 0 {
				dispatchTag = c.typeExprToTag(t.TypeArgs[0])
			}
			implWordName := c.implWordName(m.Name, dispatchTag)
			c.allocWordID(implWordName)
			if _, ok := c.dispatchTable[m.Name]; !ok {
				c.dispatchTable[m.Name] = make(map[string]int)
			}
			// Values of a union type are tagged with their variant, not the
			// type, so its impl answers for each of them.
			tags := []string{dispatchTag}
			if variants, ok := c.unionVariants[dispatchTag]; ok {
				tags = variants
			}
			for _, tag := range tags {
				c.dispatchTable[m.Name][tag] = c.wordIDs[implWordName]
			}
			switch m.Name {
			case "show", "eq", "clone":
				// Plain programs use opcodes for these; an impl makes them
				// dispatch.
				c.interfaceMethods[m.Name] = true
			}
		}
		if t.Interface == "From" && len(t.TypeArgs) > 0 {
			sourceTag := c.typeExprToTag(t.TypeArgs[0])
			fromWordName := c.implWordName("from", sourceTag)
			if fromWordID, ok := c.wordIDs[fromWordName]; ok {
				if _, ok := c.dispatchTable["into"]; !ok {
					c.dispatchTable["into"] = make(map[string]int)
				}
				tags := []string{sourceTag}
				if variants, ok := c.unionVariants[sourceTag]; ok {
					tags = variants
				}
				for _, tag := range tags {
					c.dispatchTable["into"][tag] = fromWordID
				}
			}
		}
	case ast.TopUseDecl:
		// Determine qualifier for qualified imports
		qualifier := ""
		if t.Qualified {
			qualifier = t.Qualifier
			if qualifier == "" {
				qualifier = t.Path[len(t.Path)-1]
			}
		}

		for _, imp := range t.Imports {
			if imp.Alias != "" {
				if origID, ok := c.wordIDs[imp.Name]; ok {
					c.wordIDs[imp.Alias] = origID
				}
				if vi, ok := c.variantInfos[imp.Name]; ok {
					c.variantInfos[imp.Alias] = vi
				}
			}
			// For qualified imports, also register qualifier.name → same word ID
			if qualifier != "" {
				dottedName := qualifier + "." + imp.Name
				if origID, ok := c.wordIDs[imp.Name]; ok {
					c.wordIDs[dottedName] = origID
				}
				if vi, ok := c.variantInfos[imp.Name]; ok {
					c.variantInfos[dottedName] = vi
				}
			}
		}
	}
}

func (c *Compiler) compileTopLevel(tl ast.TopLevel) {
	switch t := tl.(type) {
	case ast.TopDefinition:
		c.owner = t.Name
		wordID := c.wordIDs[t.Name]
		e := &codeEmitter{}
		scope := newLocalScope()

		for _, p := range t.Sig.Params {
			scope.allocate(p.Name)
		}
		for i := len(t.Sig.Params) - 1; i >= 0; i-- {
			slot, _ := scope.get(t.Sig.Params[i].Name)
			e.emitLocalSet(slot)
		}

		c.compileExpr(t.Body, e, scope, true)
		e.emit(OpRET)

		c.words = append(c.words, BytecodeWord{
			Name: t.Name, WordID: wordID, Code: e.code,
			LocalCount: scope.count(), NumParams: len(t.Sig.Params), IsPublic: t.Pub,
			Lines: e.lines,
		})

	case ast.TopTypeDecl:
		if len(t.Deriving) > 0 {
			c.compileDerivedImpls(t.Variants, t.Deriving)
		}

	case ast.TopImplBlock:
		typeTag := c.typeExprToTag(t.ForType)
		for _, m := range t.Methods {
			dispatchTag := typeTag
			if t.Interface == "From" && m.Name == "from" && len(t.TypeArgs) > 0 {
				dispatchTag = c.typeExprToTag(t.TypeArgs[0])
			}
			implWordName := c.implWordName(m.Name, dispatchTag)
			wordID := c.wordIDs[implWordName]
			e := &codeEmitter{}
			scope := newLocalScope()

			numParams := -1
			if lam, ok := m.Body.(ast.ExprLambda); ok {
				numParams = len(lam.Params)
				for _, p := range lam.Params {
					scope.allocate(p.Name)
				}
				for i := len(lam.Params) - 1; i >= 0; i-- {
					slot, _ := scope.get(lam.Params[i].Name)
					e.emitLocalSet(slot)
				}
				c.compileExpr(lam.Body, e, scope, true)
			} else {
				paramCount := 1
				if pc, ok := c.interfaceMethodParam[m.Name]; ok {
					paramCount = pc
				}
				numParams = paramCount
				for i := 0; i < paramCount; i++ {
					scope.allocate(fmt.Sprintf("__arg%d", i))
				}
				for i := paramCount - 1; i >= 0; i-- {
					slot, _ := scope.get(fmt.Sprintf("__arg%d", i))
					e.emitLocalSet(slot)
				}
				for i := 0; i < paramCount; i++ {
					slot, _ := scope.get(fmt.Sprintf("__arg%d", i))
					e.emitLocalGet(slot)
				}
				c.compileExpr(m.Body, e, scope, false)
				e.emit(OpTAIL_CALL_DYN)
				e.u8("number of call arguments", paramCount)
			}
			e.emit(OpRET)

			c.words = append(c.words, BytecodeWord{
				Name: implWordName, WordID: wordID, Code: e.code,
				LocalCount: scope.count(), NumParams: numParams, IsPublic: false,
				Lines: e.lines,
			})
		}
	}
}

func (c *Compiler) compileExpr(expr ast.Expr, e *codeEmitter, scope *localScope, tail bool) {
	if expr != nil {
		e.markLoc(expr.ExprLoc())
	}
	switch x := expr.(type) {
	case ast.ExprLiteral:
		c.compileLiteral(x.Value, e)

	case ast.ExprVar:
		if slot, ok := scope.get(x.Name); ok {
			e.emitLocalGet(slot)
		} else if vi, ok := c.variantInfos[x.Name]; ok && vi.arity == 0 {
			e.emitU16(OpUNION_NEW, vi.tag)
			e.code = append(e.code, 0) // arity = 0
		} else if arity := c.operationArity(x); arity > 0 {
			c.compileLambda(etaExpand(x, arity), e, scope)
		} else if wordID, ok := c.wordIDs[x.Name]; ok {
			e.emitU16(OpQUOTE, wordID)
		} else {
			strIdx := c.internString(x.Name)
			e.emitStr(strIdx)
		}

	case ast.ExprLet:
		c.compileExpr(x.Value, e, scope, false)
		slot := scope.allocate(x.Name)
		e.emitLocalSet(slot)
		if x.Body != nil {
			c.compileExpr(x.Body, e, scope, tail)
		} else {
			e.emit(OpPUSH_UNIT)
		}

	case ast.ExprIf:
		c.compileExpr(x.Cond, e, scope, false)
		elsePatch := e.emitJumpPlaceholder(OpJMP_UNLESS)
		c.compileExpr(x.Then, e, scope, tail)
		endPatch := e.emitJumpPlaceholder(OpJMP)
		e.patchJump(elsePatch)
		c.compileExpr(x.Else, e, scope, tail)
		e.patchJump(endPatch)

	case ast.ExprApply:
		c.compileApply(x, e, scope, tail)

	case ast.ExprLambda:
		c.compileLambda(x, e, scope)

	case ast.ExprMatch:
		c.compileMatch(x, e, scope, tail)

	case ast.ExprList:
		for _, el := range x.Elements {
			c.compileExpr(el, e, scope, false)
		}
		e.emitList(len(x.Elements))

	case ast.ExprTuple:
		for _, el := range x.Elements {
			c.compileExpr(el, e, scope, false)
		}
		e.emitU8(OpTUPLE_NEW, len(x.Elements))

	case ast.ExprRecord:
		if x.Spread != nil {
			c.compileExpr(x.Spread, e, scope, false)
			for _, f := range x.Fields {
				c.compileExpr(f.Value, e, scope, false)
				e.emit(OpSWAP)
				fieldID := c.internString(f.Name)
				e.emitU16(OpRECORD_SET, fieldID)
			}
		} else {
			for _, f := range x.Fields {
				c.compileExpr(f.Value, e, scope, false)
			}
			e.emitU8(OpRECORD_NEW, len(x.Fields))
			for _, f := range x.Fields {
				nameIdx := c.internString(f.Name)
				e.u16("number of distinct strings and names", nameIdx)
			}
		}

	case ast.ExprFieldAccess:
		if varExpr, ok := x.Object.(ast.ExprVar); ok {
			dottedName := varExpr.Name + "." + x.Field
			if dottedWordID, ok := c.wordIDs[dottedName]; ok && (isBuiltinName(dottedName) || !scope.has(varExpr.Name)) {
				e.emitU16(OpQUOTE, dottedWordID)
				return
			}
		}
		c.compileExpr(x.Object, e, scope, false)
		fieldID := c.internString(x.Field)
		e.emitU16(OpRECORD_GET, fieldID)

	case ast.ExprRecordUpdate:
		c.compileExpr(x.Base, e, scope, false)
		for _, f := range x.Fields {
			c.compileExpr(f.Value, e, scope, false)
			e.emit(OpSWAP)
			fieldID := c.internString(f.Name)
			e.emitU16(OpRECORD_SET, fieldID)
		}

	case ast.ExprHandle:
		c.compileHandle(x, e, scope, tail)

	case ast.ExprPerform:
		c.compilePerform(x, e, scope)

	case ast.ExprBorrow:
		c.compileExpr(x.Expr, e, scope, tail)
	case ast.ExprClone:
		c.compileExpr(x.Expr, e, scope, tail)
	case ast.ExprDiscard:
		c.compileExpr(x.Expr, e, scope, false)
		e.emit(OpDROP)
		e.emit(OpPUSH_UNIT)

	case ast.ExprPipeline, ast.ExprInfix, ast.ExprUnary, ast.ExprBlock,
		ast.ExprFor, ast.ExprRange, ast.ExprLetPattern:
		panic(fmt.Sprintf("compiler: unexpected sugared node %T — run desugar first", expr))

	default:
		panic(fmt.Sprintf("compiler: unknown node type %T", expr))
	}
}

func (c *Compiler) compileLiteral(lit ast.Literal, e *codeEmitter) {
	switch l := lit.(type) {
	case ast.LitInt:
		e.emitInt(l.Value)
	case ast.LitRat:
		idx := c.internRational(l.Value)
		e.emitU32(OpPUSH_RAT, idx)
	case ast.LitBool:
		if l.Value {
			e.emit(OpPUSH_TRUE)
		} else {
			e.emit(OpPUSH_FALSE)
		}
	case ast.LitStr:
		idx := c.internString(l.Value)
		e.emitStr(idx)
	case ast.LitUnit:
		e.emit(OpPUSH_UNIT)
	}
}

func (c *Compiler) compileApply(expr ast.ExprApply, e *codeEmitter, scope *localScope, tail bool) {
	if varExpr, ok := expr.Fn.(ast.ExprVar); ok {
		name := varExpr.Name
		// Nothing the program defines hides the builtin behind an operator;
		// everything else resolves local, then top-level, then builtin.
		isLocal := !varExpr.Builtin && scope.has(name)
		_, isWord := c.wordParams[name]
		isWord = isWord && !varExpr.Builtin
		wordID, isKnownWord := c.wordIDs[name]
		if builtinID, ok := vmBuiltins[name]; ok && varExpr.Builtin {
			wordID = builtinID
		}

		// Effect operation
		if _, isEffect := c.effectOps[name]; isEffect && !isWord && !varExpr.Builtin {
			if !isLocal {
				effectID := c.internString(name)
				for _, arg := range expr.Args {
					c.compileExpr(arg, e, scope, false)
				}
				e.emit(OpEFFECT_PERFORM)
				e.u16("number of distinct strings and names", effectID)
				e.u8("number of call arguments", len(expr.Args))
				return
			}
		}

		// Variant constructor
		if vi, ok := c.variantInfos[name]; ok && vi.arity > 0 && len(expr.Args) >= vi.arity {
			for _, arg := range expr.Args {
				c.compileExpr(arg, e, scope, false)
			}
			e.emitU16(OpUNION_NEW, vi.tag)
			e.u8("number of variant fields", vi.arity)
			return
		}

		// a != b is the negation of an Eq impl.
		if name == "neq" && !isWord && !isLocal && c.interfaceMethods["eq"] && len(expr.Args) == 2 {
			eq := ast.ExprVar{Name: "eq", Loc: varExpr.Loc, Builtin: true}
			c.compileApply(ast.ExprApply{Fn: eq, Args: expr.Args, Loc: expr.Loc}, e, scope, false)
			e.emit(OpNOT)
			return
		}

		// Interface method dispatch
		dispatches := c.interfaceMethods[name] && !isWord &&
			(!varExpr.Builtin || operatorMethods[name])
		if dispatches && (len(expr.Args) == 0 || len(expr.Args) >= c.interfaceMethodParam[name]) {
			if !isLocal {
				for _, arg := range expr.Args {
					c.compileExpr(arg, e, scope, false)
				}
				methodIdx := c.internString(name)
				e.emit(OpDISPATCH)
				e.u16("number of distinct strings and names", methodIdx)
				e.u8("number of call arguments", len(expr.Args))
				return
			}
		}

		// Builtins and top-level words — but locals shadow both, so a
		// parameter named e.g. 'next' or 'map' called as a function goes
		// through the dynamic-call path below instead.
		if !isLocal && !dispatches {
			// Builtin direct opcode
			if ops, ok := builtinOps[name]; ok && !isWord && takesExactly(name, len(expr.Args)) {
				for _, arg := range expr.Args {
					c.compileExpr(arg, e, scope, false)
				}
				e.code = append(e.code, ops...)
				return
			}

			// Known word. Static calls require an exact arity match; partial
			// and over-application go through the dynamic path below, where
			// the VM adapts the call (functions are curried).
			if isKnownWord {
				if want := c.wordParams[name]; want == len(expr.Args) || !isWord && takesExactly(name, len(expr.Args)) {
					for _, arg := range expr.Args {
						c.compileExpr(arg, e, scope, false)
					}
					if tail {
						e.emitU16(OpTAIL_CALL, wordID)
					} else {
						e.emitU16(OpCALL, wordID)
					}
					return
				}
			}
		}
	}

	// Dotted builtin calls (str.cat, http.get, etc.)
	if fa, ok := expr.Fn.(ast.ExprFieldAccess); ok {
		// A builtin's dotted name means the builtin even where a local has the
		// module's name: `let json = json.dec(s)` is common.
		var dottedName string
		varExpr, ok := fa.Object.(ast.ExprVar)
		if ok {
			dottedName = varExpr.Name + "." + fa.Field
			ok = takesExactly(dottedName, len(expr.Args)) && (isBuiltinName(dottedName) || !scope.has(varExpr.Name))
		}
		if ok {
			if ops, ok := builtinOps[dottedName]; ok {
				for _, arg := range expr.Args {
					c.compileExpr(arg, e, scope, false)
				}
				e.code = append(e.code, ops...)
				return
			}
			if dottedWordID, ok := c.wordIDs[dottedName]; ok {
				for _, arg := range expr.Args {
					c.compileExpr(arg, e, scope, false)
				}
				if tail {
					e.emitU16(OpTAIL_CALL, dottedWordID)
				} else {
					e.emitU16(OpCALL, dottedWordID)
				}
				return
			}
		}
	}

	// Dynamic call
	for _, arg := range expr.Args {
		c.compileExpr(arg, e, scope, false)
	}
	c.compileExpr(expr.Fn, e, scope, false)
	if tail {
		e.emit(OpTAIL_CALL_DYN)
	} else {
		e.emit(OpCALL_DYN)
	}
	e.u8("number of call arguments", len(expr.Args))
}

// operatorMethods are the interface methods that syntax calls: == through
// Eq, and string interpolation through Show. No other operator dispatches.
var operatorMethods = map[string]bool{"eq": true, "show": true}

// operationArity returns the parameter count of an effect operation,
// interface method or constructor used as a value, and 0 for other names.
// These have no word of their own to refer to.
func (c *Compiler) operationArity(v ast.ExprVar) int {
	if _, isWord := c.wordParams[v.Name]; isWord || v.Builtin {
		return 0
	}
	if n, ok := c.effectOps[v.Name]; ok {
		return n
	}
	if vi, ok := c.variantInfos[v.Name]; ok {
		return vi.arity
	}
	if c.interfaceMethods[v.Name] {
		return c.interfaceMethodParam[v.Name]
	}
	if v.Name == "neq" && c.interfaceMethods["eq"] {
		return 2 // the negation of an Eq impl; see compileApply
	}
	return 0
}

// etaExpand turns the name of an operation into fn(p0, ...) => op(p0, ...).
func etaExpand(op ast.ExprVar, arity int) ast.ExprLambda {
	lam := ast.ExprLambda{Loc: op.Loc}
	call := ast.ExprApply{Fn: op, Loc: op.Loc}
	for i := 0; i < arity; i++ {
		name := fmt.Sprintf("__arg%d", i)
		lam.Params = append(lam.Params, ast.Param{Name: name})
		call.Args = append(call.Args, ast.ExprVar{Name: name, Loc: op.Loc})
	}
	lam.Body = call
	return lam
}

// compileHandle turns the arms and the handled expression into functions,
// which HANDLE takes from the stack.
func (c *Compiler) compileHandle(expr ast.ExprHandle, e *codeEmitter, scope *localScope, tail bool) {
	var returnArm *ast.HandlerArm
	var ops []ast.HandlerArm
	for i, arm := range expr.Arms {
		if arm.Name == "return" {
			returnArm = &expr.Arms[i]
		} else {
			ops = append(ops, arm)
		}
	}
	for _, arm := range ops {
		resume := arm.ResumeName
		if resume == "" {
			resume = "_"
		}
		params := append(append([]ast.Param{}, arm.Params...), ast.Param{Name: resume})
		c.compileLambda(ast.ExprLambda{Params: params, Body: arm.Body, Loc: arm.Body.ExprLoc()}, e, scope)
	}
	if returnArm != nil {
		params := returnArm.Params
		if len(params) == 0 {
			params = []ast.Param{{Name: "_"}}
		}
		c.compileLambda(ast.ExprLambda{Params: params, Body: returnArm.Body, Loc: returnArm.Body.ExprLoc()}, e, scope)
	} else {
		e.emit(OpPUSH_UNIT)
	}
	c.compileLambda(ast.ExprLambda{Body: expr.Expr, Loc: expr.Loc}, e, scope)

	e.emit(OpHANDLE)
	if tail {
		e.u8("tail position", 1)
	} else {
		e.u8("tail position", 0)
	}
	e.u8("number of handler arms", len(ops))
	for _, arm := range ops {
		e.u16("number of distinct strings and names", c.internString(arm.Name))
		e.u8("number of handler parameters", len(arm.Params))
	}
}

func (c *Compiler) compilePerform(expr ast.ExprPerform, e *codeEmitter, scope *localScope) {
	op, args := expr.Expr, []ast.Expr(nil)
	if apply, ok := op.(ast.ExprApply); ok {
		op, args = apply.Fn, apply.Args
	}
	name, ok := op.(ast.ExprVar)
	if !ok {
		// The checker reports this; there is nothing to perform.
		c.compileExpr(expr.Expr, e, scope, false)
		return
	}
	for _, arg := range args {
		c.compileExpr(arg, e, scope, false)
	}
	e.emit(OpEFFECT_PERFORM)
	e.u16("number of distinct strings and names", c.internString(name.Name))
	e.u8("number of call arguments", len(args))
}

func (c *Compiler) compileLambda(expr ast.ExprLambda, e *codeEmitter, scope *localScope) {
	paramNames := make(map[string]bool, len(expr.Params))
	for _, p := range expr.Params {
		paramNames[p.Name] = true
	}
	var freeVars []string
	c.findFreeVars(expr.Body, paramNames, scope, &freeVars)

	lambdaName := fmt.Sprintf("__lambda_%d", c.nextWordID)
	lambdaWordID := c.allocWordID(lambdaName)

	c.lambdaBodies = append(c.lambdaBodies, deferredLambda{
		owner: c.owner, name: lambdaName, params: expr.Params,
		body: expr.Body, captures: freeVars,
	})

	if len(freeVars) == 0 {
		e.emitU16(OpQUOTE, lambdaWordID)
	} else {
		for _, v := range freeVars {
			if slot, ok := scope.get(v); ok {
				e.emitLocalGet(slot)
			}
		}
		e.emit(OpCLOSURE)
		e.u16("number of functions", lambdaWordID)
		e.u8("number of variables a function captures", len(freeVars))
	}
}

func (c *Compiler) findFreeVars(expr ast.Expr, bound map[string]bool, scope *localScope, free *[]string) {
	seen := make(map[string]bool)
	var collect func(ast.Expr, map[string]bool)
	collect = func(ex ast.Expr, localBound map[string]bool) {
		switch x := ex.(type) {
		case ast.ExprVar:
			if !localBound[x.Name] {
				if _, ok := scope.get(x.Name); ok && !seen[x.Name] {
					seen[x.Name] = true
					*free = append(*free, x.Name)
				}
			}
		case ast.ExprLiteral:
			// nop
		case ast.ExprLet:
			collect(x.Value, localBound)
			next := copySet(localBound)
			next[x.Name] = true
			if x.Body != nil {
				collect(x.Body, next)
			}
		case ast.ExprIf:
			collect(x.Cond, localBound)
			collect(x.Then, localBound)
			collect(x.Else, localBound)
		case ast.ExprApply:
			collect(x.Fn, localBound)
			for _, a := range x.Args {
				collect(a, localBound)
			}
		case ast.ExprLambda:
			inner := copySet(localBound)
			for _, p := range x.Params {
				inner[p.Name] = true
			}
			collect(x.Body, inner)
		case ast.ExprMatch:
			collect(x.Subject, localBound)
			for _, arm := range x.Arms {
				armBound := copySet(localBound)
				for _, name := range ast.PatternVars(arm.Pattern) {
					armBound[name] = true
				}
				if arm.Guard != nil {
					collect(arm.Guard, armBound)
				}
				collect(arm.Body, armBound)
			}
		case ast.ExprList:
			for _, el := range x.Elements {
				collect(el, localBound)
			}
		case ast.ExprTuple:
			for _, el := range x.Elements {
				collect(el, localBound)
			}
		case ast.ExprRecord:
			for _, f := range x.Fields {
				collect(f.Value, localBound)
			}
			if x.Spread != nil {
				collect(x.Spread, localBound)
			}
		case ast.ExprFieldAccess:
			collect(x.Object, localBound)
		case ast.ExprHandle:
			collect(x.Expr, localBound)
			for _, arm := range x.Arms {
				armBound := copySet(localBound)
				for _, p := range arm.Params {
					armBound[p.Name] = true
				}
				if arm.ResumeName != "" {
					armBound[arm.ResumeName] = true
				}
				collect(arm.Body, armBound)
			}
		case ast.ExprPerform:
			collect(x.Expr, localBound)
		case ast.ExprRecordUpdate:
			collect(x.Base, localBound)
			for _, f := range x.Fields {
				collect(f.Value, localBound)
			}
		case ast.ExprBorrow:
			collect(x.Expr, localBound)
		case ast.ExprClone:
			collect(x.Expr, localBound)
		case ast.ExprDiscard:
			collect(x.Expr, localBound)
		}
	}
	collect(expr, bound)
}

func (c *Compiler) flushLambdaBodies() {
	for len(c.lambdaBodies) > 0 {
		pending := c.lambdaBodies
		c.lambdaBodies = nil

		for _, lam := range pending {
			wordID := c.wordIDs[lam.name]
			c.owner = lam.owner
			e := &codeEmitter{}
			bodyScope := newLocalScope()

			for _, p := range lam.params {
				bodyScope.allocate(p.Name)
			}
			for _, cap := range lam.captures {
				bodyScope.allocate(cap)
			}

			// Pop captures first (on top), then args
			for i := len(lam.captures) - 1; i >= 0; i-- {
				slot, _ := bodyScope.get(lam.captures[i])
				e.emitLocalSet(slot)
			}
			for i := len(lam.params) - 1; i >= 0; i-- {
				slot, _ := bodyScope.get(lam.params[i].Name)
				e.emitLocalSet(slot)
			}

			c.compileExpr(lam.body, e, bodyScope, true)
			e.emit(OpRET)

			c.words = append(c.words, BytecodeWord{
				Name: lam.name, Owner: lam.owner, WordID: wordID, Code: e.code,
				LocalCount: bodyScope.count(), NumParams: len(lam.params), IsPublic: false,
				Lines: e.lines,
			})
		}
	}
}

func (c *Compiler) compileMatch(expr ast.ExprMatch, e *codeEmitter, scope *localScope, tail bool) {
	c.compileExpr(expr.Subject, e, scope, false)
	subjectSlot := scope.allocate("__match_subject")
	e.emitLocalSet(subjectSlot)

	// Every arm is tested, the last one included: the checker cannot prove
	// that a match on an Any value is exhaustive, and running an arm whose
	// pattern does not match gives a wrong answer without an error.
	var endPatches, failPatches []int
	for _, arm := range expr.Arms {
		for _, patch := range failPatches {
			e.patchJump(patch)
		}
		armScope := scope.child()
		failPatches = c.compilePatternTest(arm.Pattern, subjectSlot, e, armScope)
		if arm.Guard != nil {
			c.compileExpr(arm.Guard, e, armScope, false)
			failPatches = append(failPatches, e.emitJumpPlaceholder(OpJMP_UNLESS))
		}
		c.compileExpr(arm.Body, e, armScope, tail)
		if len(failPatches) == 0 {
			break // matches everything, so later arms are unreachable
		}
		endPatches = append(endPatches, e.emitJumpPlaceholder(OpJMP))
	}

	if len(failPatches) > 0 || len(expr.Arms) == 0 {
		for _, patch := range failPatches {
			e.patchJump(patch)
		}
		e.markLoc(expr.Loc)
		e.emitLocalGet(subjectSlot)
		e.emit(OpMATCH_FAIL)
	}

	for _, p := range endPatches {
		e.patchJump(p)
	}
}

// compilePatternTest emits code that tests pat against subjectSlot and binds
// its variables. It returns the jump placeholders (to be patched to the next
// arm) taken when the pattern does not match; an empty slice means the
// pattern matches unconditionally. Tests are emitted for nested refutable
// patterns too, so a later sub-test only runs once the earlier ones passed.
func (c *Compiler) compilePatternTest(pat ast.Pattern, subjectSlot int, e *codeEmitter, scope *localScope) []int {
	var patches []int
	switch p := pat.(type) {
	case ast.PatWildcard:
		// matches anything, binds nothing

	case ast.PatVar:
		e.emitLocalGet(subjectSlot)
		e.emitLocalSet(scope.allocate(p.Name))

	case ast.PatLiteral:
		e.emitLocalGet(subjectSlot)
		c.compileLiteral(p.Value, e)
		e.emit(OpEQ)
		patches = append(patches, e.emitJumpPlaceholder(OpJMP_UNLESS))

	case ast.PatVariant:
		vi, known := c.variantInfos[p.Name]
		if !known {
			e.fail("E010", fmt.Sprintf("unknown variant '%s' in pattern", p.Name))
		}
		c.emitKindTest(e, subjectSlot, 2, 0xFF, &patches)
		e.emitLocalGet(subjectSlot)
		e.emit(OpVARIANT_TAG)
		e.emitInt(int64(vi.tag))
		e.emit(OpEQ)
		patches = append(patches, e.emitJumpPlaceholder(OpJMP_UNLESS))
		for i, argPat := range p.Args {
			sub := c.testProjected(argPat, e, scope,
				func() {
					e.emitLocalGet(subjectSlot)
					e.emitU8(OpVARIANT_FIELD, i)
				},
				fmt.Sprintf("__variant_arg_%d_%d", subjectSlot, i))
			patches = append(patches, sub...)
		}

	case ast.PatTuple:
		c.emitKindTest(e, subjectSlot, 1, byte(len(p.Elements)), &patches)
		for i, elPat := range p.Elements {
			sub := c.testProjected(elPat, e, scope,
				func() {
					e.emitLocalGet(subjectSlot)
					e.emitU8(OpTUPLE_GET, i)
				},
				fmt.Sprintf("__tuple_el_%d_%d", subjectSlot, i))
			patches = append(patches, sub...)
		}

	case ast.PatRecord:
		c.emitKindTest(e, subjectSlot, 3, 0xFF, &patches)
		for _, pf := range p.Fields {
			e.emitLocalGet(subjectSlot)
			e.emitU16(OpRECORD_HAS, c.internString(pf.Name))
			patches = append(patches, e.emitJumpPlaceholder(OpJMP_UNLESS))
		}
		for _, pf := range p.Fields {
			pf := pf
			if pf.Pattern != nil {
				sub := c.testProjected(pf.Pattern, e, scope,
					func() {
						e.emitLocalGet(subjectSlot)
						fieldID := c.internString(pf.Name)
						e.emitU16(OpRECORD_GET, fieldID)
					},
					fmt.Sprintf("__rec_field_%d_%s", subjectSlot, pf.Name))
				patches = append(patches, sub...)
			} else {
				e.emitLocalGet(subjectSlot)
				fieldID := c.internString(pf.Name)
				e.emitU16(OpRECORD_GET, fieldID)
				slot := scope.allocate(pf.Name)
				e.emitLocalSet(slot)
			}
		}
		c.compileRecordRest(p, subjectSlot, e, scope)

	case ast.PatList:
		c.emitKindTest(e, subjectSlot, 0, 0xFF, &patches)
		e.emitLocalGet(subjectSlot)
		e.emit(OpLIST_LEN)
		e.emitInt(int64(len(p.Elements)))
		if p.HasRest {
			e.emit(OpGTE)
		} else {
			e.emit(OpEQ)
		}
		patches = append(patches, e.emitJumpPlaceholder(OpJMP_UNLESS))
		patches = append(patches, c.compileListParts(p, subjectSlot, e, scope)...)

	case ast.PatOr:
		// Each alternative binds in a scope of its own; the one that matches
		// copies its variables to slots they all share.
		names := ast.PatternVars(p)
		shared := make([]int, len(names))
		for i, name := range names {
			shared[i] = scope.allocate(name)
		}
		var matched []int
		for _, alt := range p.Alts {
			for _, patch := range patches {
				e.patchJump(patch)
			}
			altScope := scope.child()
			patches = c.compilePatternTest(alt, subjectSlot, e, altScope)
			for i, name := range names {
				slot, _ := altScope.get(name)
				e.emitLocalGet(slot)
				e.emitLocalSet(shared[i])
			}
			if len(patches) == 0 {
				break // matches everything, so later alternatives are unreachable
			}
			matched = append(matched, e.emitJumpPlaceholder(OpJMP))
		}
		if len(patches) > 0 {
			patches = []int{c.mergeJumps(patches, e)}
		}
		for _, patch := range matched {
			e.patchJump(patch)
		}
	}
	return patches
}

// mergeJumps lands the given jumps here and returns one jump that continues
// for all of them.
func (c *Compiler) mergeJumps(patches []int, e *codeEmitter) int {
	for _, patch := range patches {
		e.patchJump(patch)
	}
	return e.emitJumpPlaceholder(OpJMP)
}

// testProjected loads a projected sub-value (variant field, tuple element,
// record field, list element) via emitLoad, then binds or tests pat against
// it, returning any fail-jump placeholders.
func (c *Compiler) testProjected(pat ast.Pattern, e *codeEmitter, scope *localScope, emitLoad func(), tempName string) []int {
	switch sp := pat.(type) {
	case ast.PatWildcard:
		return nil
	case ast.PatVar:
		emitLoad()
		slot := scope.allocate(sp.Name)
		e.emitLocalSet(slot)
		return nil
	default:
		emitLoad()
		tempSlot := scope.allocate(tempName)
		e.emitLocalSet(tempSlot)
		return c.compilePatternTest(pat, tempSlot, e, scope)
	}
}

// emitKindTest guards a shape-dependent pattern test: the subject must have
// the given runtime kind (and tuple arity) or the arm fails instead of
// trapping. This matters when matching Any-typed values whose shape varies
// between arms (e.g. Some([..]) vs Some((a, b))).
func (c *Compiler) emitKindTest(e *codeEmitter, subjectSlot int, kind, arity byte, patches *[]int) {
	e.emitLocalGet(subjectSlot)
	e.emitU8(OpKIND_TEST, int(kind))
	e.code = append(e.code, arity)
	*patches = append(*patches, e.emitJumpPlaceholder(OpJMP_UNLESS))
}

// compileRecordRest binds a record pattern's `| rest` capture, if any.
func (c *Compiler) compileRecordRest(p ast.PatRecord, subjectSlot int, e *codeEmitter, scope *localScope) {
	if p.Rest == "" || p.Rest == "_" {
		return
	}
	e.emitLocalGet(subjectSlot)
	e.emitU8(OpRECORD_REST, len(p.Fields))
	for _, pf := range p.Fields {
		nameIdx := c.internString(pf.Name)
		e.u16("number of distinct strings and names", nameIdx)
	}
	slot := scope.allocate(p.Rest)
	e.emitLocalSet(slot)
}

// compileListParts tests and binds a list pattern's fixed elements and binds
// its rest capture. Elements before the rest index from the front; elements
// after the rest index from the back. The caller has already emitted the
// length test.
func (c *Compiler) compileListParts(p ast.PatList, subjectSlot int, e *codeEmitter, scope *localScope) []int {
	var patches []int
	prefix := p.Elements
	var suffix []ast.Pattern
	if p.HasRest {
		prefix = p.Elements[:p.RestIndex]
		suffix = p.Elements[p.RestIndex:]
	}

	handle := func(elPat ast.Pattern, emitLoad func(), tempName string) {
		patches = append(patches, c.testProjected(elPat, e, scope, emitLoad, tempName)...)
	}

	for i, elPat := range prefix {
		i := i
		handle(elPat, func() {
			e.emitLocalGet(subjectSlot)
			e.emitInt(int64(i))
			e.emit(OpLIST_IDX)
		}, fmt.Sprintf("__list_el_%d_%d", subjectSlot, i))
	}
	for m, elPat := range suffix {
		fromEnd := len(suffix) - m
		handle(elPat, func() {
			e.emitLocalGet(subjectSlot)
			e.emitLocalGet(subjectSlot)
			e.emit(OpLIST_LEN)
			e.emitInt(int64(fromEnd))
			e.emit(OpSUB)
			e.emit(OpLIST_IDX)
		}, fmt.Sprintf("__list_sfx_%d_%d", subjectSlot, m))
	}

	if p.HasRest && p.Rest != "" && p.Rest != "_" {
		// rest = col.take(col.drop(xs, prefixLen), len(xs) - prefixLen - suffixLen)
		e.emitLocalGet(subjectSlot)
		e.emitInt(int64(len(prefix)))
		e.emitU16(OpCALL, vmBuiltins["col.drop"])
		if len(suffix) > 0 {
			e.emitLocalGet(subjectSlot)
			e.emit(OpLIST_LEN)
			e.emitInt(int64(len(prefix)+len(suffix)))
			e.emit(OpSUB)
			e.emitU16(OpCALL, vmBuiltins["col.take"])
		}
		slot := scope.allocate(p.Rest)
		e.emitLocalSet(slot)
	}
	return patches
}

// implWordName names the word of a written impl. A union type's differs from
// the per-variant words that deriving creates, since a type and a variant
// (of itself or another type) may share a name.
func (c *Compiler) implWordName(method, typeTag string) string {
	if _, ok := c.unionVariants[typeTag]; ok {
		return method + "$type$" + typeTag
	}
	return method + "$" + typeTag
}

func (c *Compiler) typeExprToTag(te ast.TypeExpr) string {
	switch t := te.(type) {
	case ast.TypeName:
		if c.recordTypes[t.Name] {
			return "Record"
		}
		return t.Name
	case ast.TypeList:
		return "List"
	case ast.TypeTuple:
		return "Tuple"
	case ast.TypeRecord:
		return "Record"
	case ast.TypeGeneric:
		if c.recordTypes[t.Name] {
			return "Record"
		}
		return t.Name
	default:
		return "?"
	}
}

func (c *Compiler) registerBuiltinImpls() {
	c.interfaceMethods["cmp"] = true
	c.interfaceMethodParam["cmp"] = 2
	// These dispatch only once the program has an impl of them.
	c.interfaceMethodParam["show"] = 1
	c.interfaceMethodParam["eq"] = 2
	c.interfaceMethodParam["clone"] = 1

	for _, prim := range []string{"Int", "Rat", "Str"} {
		implName := "cmp$" + prim
		if _, ok := c.dispatchTable["cmp"]; !ok {
			c.dispatchTable["cmp"] = make(map[string]int)
		}
		c.dispatchTable["cmp"][prim] = c.wordIDs[implName]
	}
	// The runtime orders these with the same builtin.
	for _, prim := range []string{"Bool", "Byte", "Unit"} {
		c.dispatchTable["cmp"][prim] = c.wordIDs["cmp$Int"]
	}

	c.interfaceMethods["default"] = true
	c.interfaceMethodParam["default"] = 1
	c.interfaceMethods["from"] = true
	c.interfaceMethodParam["from"] = 1
	c.interfaceMethods["into"] = true
	c.interfaceMethodParam["into"] = 1

	c.registerPrimitiveDefaultImpls()
}

func (c *Compiler) registerPrimitiveDefaultImpls() {
	emitDefault := func(typeTag string, emitValue func(e *codeEmitter)) {
		implName := "default$" + typeTag
		wordID := c.allocWordID(implName)
		e := &codeEmitter{}
		e.emit(OpDROP)
		emitValue(e)
		e.emit(OpRET)
		c.words = append(c.words, BytecodeWord{Name: implName, WordID: wordID, Code: e.code, NumParams: -1, IsPublic: false})
		if _, ok := c.dispatchTable["default"]; !ok {
			c.dispatchTable["default"] = make(map[string]int)
		}
		c.dispatchTable["default"][typeTag] = wordID
	}
	emitDefault("Int", func(e *codeEmitter) { e.emitInt(0) })
	emitDefault("Rat", func(e *codeEmitter) { e.emitU32(OpPUSH_RAT, c.internRational(0.0)) })
	emitDefault("Bool", func(e *codeEmitter) { e.emit(OpPUSH_FALSE) })
	emitDefault("Str", func(e *codeEmitter) { e.emitStr(c.internString("")) })
	emitDefault("Unit", func(e *codeEmitter) { e.emit(OpPUSH_UNIT) })
}

func (c *Compiler) finalizeBuiltinImpls() {
	makeImplWord := func(name, typeTag string, opcodes []byte) {
		implName := name + "$" + typeTag
		if _, ok := c.wordIDs[implName]; ok {
			return
		}
		wordID := c.allocWordID(implName)
		code := make([]byte, len(opcodes)+1)
		copy(code, opcodes)
		code[len(opcodes)] = OpRET
		c.words = append(c.words, BytecodeWord{
			Name: implName, WordID: wordID, Code: code, NumParams: -1, IsPublic: false,
		})
		if _, ok := c.dispatchTable[name]; !ok {
			c.dispatchTable[name] = make(map[string]int)
		}
		dt := c.dispatchTable[name]
		if _, ok := dt[typeTag]; !ok {
			dt[typeTag] = wordID
		}
	}

	if c.interfaceMethods["show"] {
		for _, prim := range []string{"Int", "Rat", "Bool", "Str", "Unit"} {
			makeImplWord("show", prim, []byte{OpTO_STR})
		}
	}
	if c.interfaceMethods["eq"] {
		for _, prim := range []string{"Int", "Rat", "Bool", "Str"} {
			makeImplWord("eq", prim, []byte{OpEQ})
		}
	}
	if c.interfaceMethods["clone"] {
		for _, prim := range []string{"Int", "Rat", "Bool", "Str", "Unit"} {
			makeImplWord("clone", prim, nil)
		}
	}

	registerRecordBuiltin := func(methodName, builtinName string) {
		if !c.interfaceMethods[methodName] {
			return
		}
		wordID, ok := c.wordIDs[builtinName]
		if !ok {
			return
		}
		if _, ok := c.dispatchTable[methodName]; !ok {
			c.dispatchTable[methodName] = make(map[string]int)
		}
		dt := c.dispatchTable[methodName]
		if _, ok := dt["Record"]; !ok {
			dt["Record"] = wordID
		}
	}
	registerRecordBuiltin("show", "show$Record")
	registerRecordBuiltin("eq", "eq$Record")
	registerRecordBuiltin("clone", "clone$Record")
	registerRecordBuiltin("cmp", "cmp$Record")
	registerRecordBuiltin("default", "default$Record")

	registerCompositeBuiltin := func(methodName, typeTag, builtinName string) {
		if !c.interfaceMethods[methodName] {
			return
		}
		wordID, ok := c.wordIDs[builtinName]
		if !ok {
			return
		}
		if _, ok := c.dispatchTable[methodName]; !ok {
			c.dispatchTable[methodName] = make(map[string]int)
		}
		dt := c.dispatchTable[methodName]
		if _, ok := dt[typeTag]; !ok {
			dt[typeTag] = wordID
		}
	}
	for _, entry := range []struct{ method, typeTag, builtin string }{
		{"show", "List", "show$List"}, {"eq", "List", "eq$List"}, {"clone", "List", "clone$List"},
		{"cmp", "List", "cmp$List"},
		{"show", "Tuple", "show$Tuple"}, {"eq", "Tuple", "eq$Tuple"}, {"clone", "Tuple", "clone$Tuple"},
		{"cmp", "Tuple", "cmp$Tuple"},
		{"show", "Dict", "show$Dict"}, {"eq", "Dict", "eq$Dict"}, {"clone", "Dict", "clone$Dict"},
		{"clone", "Ref", "clone$Ref"},
	} {
		registerCompositeBuiltin(entry.method, entry.typeTag, entry.builtin)
	}
}

func (c *Compiler) registerDerivedImplIDs(variants []ast.Variant, deriving []string) {
	registerImpl := func(methodName, variantName string) {
		implName := methodName + "$" + variantName
		if _, ok := c.wordIDs[implName]; ok {
			return
		}
		c.allocWordID(implName)
		if _, ok := c.dispatchTable[methodName]; !ok {
			c.dispatchTable[methodName] = make(map[string]int)
		}
		c.dispatchTable[methodName][variantName] = c.wordIDs[implName]
		c.interfaceMethods[methodName] = true
	}

	for _, iface := range deriving {
		switch iface {
		case "Show":
			for _, v := range variants {
				registerImpl("show", v.Name)
			}
		case "Eq":
			for _, v := range variants {
				registerImpl("eq", v.Name)
			}
		case "Clone":
			for _, v := range variants {
				registerImpl("clone", v.Name)
			}
		case "Ord":
			for _, v := range variants {
				registerImpl("cmp", v.Name)
			}
		case "Default":
			for _, v := range variants {
				if len(v.Fields) == 0 {
					registerImpl("default", v.Name)
					break
				}
			}
		}
	}
}

func (c *Compiler) compileDerivedImpls(variants []ast.Variant, deriving []string) {
	for _, iface := range deriving {
		switch iface {
		case "Show":
			for _, v := range variants {
				c.compileDerivedShow(v)
			}
		case "Eq":
			for _, v := range variants {
				c.compileDerivedEq(v)
			}
		case "Clone":
			for _, v := range variants {
				c.compileDerivedClone(v)
			}
		case "Ord":
			c.compileDerivedOrd(variants)
		case "Default":
			for _, v := range variants {
				if len(v.Fields) == 0 {
					c.compileDerivedDefault(v)
					break
				}
			}
		}
	}
}

func (c *Compiler) compileDerivedShow(v ast.Variant) {
	implName := "show$" + v.Name
	wordID := c.wordIDs[implName]
	e := &codeEmitter{}
	scope := newLocalScope()
	selfSlot := scope.allocate("self")
	e.emitLocalSet(selfSlot)

	if len(v.Fields) == 0 {
		e.emitStr(c.internString(ast.SourceName(v.Name)))
	} else {
		e.emitStr(c.internString(ast.SourceName(v.Name)+"("))
		for i := 0; i < len(v.Fields); i++ {
			if i > 0 {
				e.emitStr(c.internString(", "))
				e.emit(OpSTR_CAT)
			}
			e.emitLocalGet(selfSlot)
			e.emitU8(OpVARIANT_FIELD, i)
			showIdx := c.internString("show")
			e.emit(OpDISPATCH)
			e.u16("number of distinct strings and names", showIdx)
			e.code = append(e.code, 1)
			e.emit(OpSTR_CAT)
		}
		e.emitStr(c.internString(")"))
		e.emit(OpSTR_CAT)
	}
	e.emit(OpRET)
	c.words = append(c.words, BytecodeWord{
		Name: implName, WordID: wordID, Code: e.code,
		LocalCount: scope.count(), NumParams: -1, IsPublic: false,
	})
}

func (c *Compiler) compileDerivedEq(v ast.Variant) {
	implName := "eq$" + v.Name
	wordID := c.wordIDs[implName]
	e := &codeEmitter{}
	scope := newLocalScope()
	aSlot := scope.allocate("a")
	bSlot := scope.allocate("b")
	e.emitLocalSet(bSlot)
	e.emitLocalSet(aSlot)

	e.emitLocalGet(aSlot)
	e.emit(OpVARIANT_TAG)
	e.emitLocalGet(bSlot)
	e.emit(OpVARIANT_TAG)
	e.emit(OpEQ)
	tagMismatch := e.emitJumpPlaceholder(OpJMP_UNLESS)

	var falseJumps []int

	if len(v.Fields) == 0 {
		e.emit(OpPUSH_TRUE)
	} else {
		for i := 0; i < len(v.Fields); i++ {
			e.emitLocalGet(aSlot)
			e.emitU8(OpVARIANT_FIELD, i)
			e.emitLocalGet(bSlot)
			e.emitU8(OpVARIANT_FIELD, i)
			eqIdx := c.internString("eq")
			e.emit(OpDISPATCH)
			e.u16("number of distinct strings and names", eqIdx)
			e.code = append(e.code, 2)
			if i < len(v.Fields)-1 {
				falseJumps = append(falseJumps, e.emitJumpPlaceholder(OpJMP_UNLESS))
			}
		}
	}
	endPatch := e.emitJumpPlaceholder(OpJMP)

	e.patchJump(tagMismatch)
	for _, fj := range falseJumps {
		e.patchJump(fj)
	}
	e.emit(OpPUSH_FALSE)

	e.patchJump(endPatch)
	e.emit(OpRET)
	c.words = append(c.words, BytecodeWord{
		Name: implName, WordID: wordID, Code: e.code,
		LocalCount: scope.count(), NumParams: -1, IsPublic: false,
	})
}

func (c *Compiler) compileDerivedClone(v ast.Variant) {
	implName := "clone$" + v.Name
	wordID := c.wordIDs[implName]
	e := &codeEmitter{}
	scope := newLocalScope()
	selfSlot := scope.allocate("self")
	e.emitLocalSet(selfSlot)

	if len(v.Fields) == 0 {
		e.emitLocalGet(selfSlot)
	} else {
		vi := c.variantInfos[v.Name]
		for i := 0; i < len(v.Fields); i++ {
			e.emitLocalGet(selfSlot)
			e.emitU8(OpVARIANT_FIELD, i)
			cloneIdx := c.internString("clone")
			e.emit(OpDISPATCH)
			e.u16("number of distinct strings and names", cloneIdx)
			e.code = append(e.code, 1)
		}
		e.emitU16(OpUNION_NEW, vi.tag)
		e.u8("number of variant fields", len(v.Fields))
	}
	e.emit(OpRET)
	c.words = append(c.words, BytecodeWord{
		Name: implName, WordID: wordID, Code: e.code,
		LocalCount: scope.count(), NumParams: -1, IsPublic: false,
	})
}

func (c *Compiler) compileDerivedOrd(variants []ast.Variant) {
	for _, v := range variants {
		implName := "cmp$" + v.Name
		wordID := c.wordIDs[implName]
		e := &codeEmitter{}
		scope := newLocalScope()
		aSlot := scope.allocate("a")
		bSlot := scope.allocate("b")
		e.emitLocalSet(bSlot)
		e.emitLocalSet(aSlot)

		aTagSlot := scope.allocate("atag")
		bTagSlot := scope.allocate("btag")

		e.emitLocalGet(aSlot)
		e.emit(OpVARIANT_TAG)
		e.emitLocalSet(aTagSlot)

		e.emitLocalGet(bSlot)
		e.emit(OpVARIANT_TAG)
		e.emitLocalSet(bTagSlot)

		var doneJumps []int

		e.emitLocalGet(aTagSlot)
		e.emitLocalGet(bTagSlot)
		e.emit(OpLT)
		notLt := e.emitJumpPlaceholder(OpJMP_UNLESS)
		e.emitU16(OpUNION_NEW, c.variantInfos["Lt"].tag)
		e.code = append(e.code, 0)
		doneJumps = append(doneJumps, e.emitJumpPlaceholder(OpJMP))
		e.patchJump(notLt)

		e.emitLocalGet(aTagSlot)
		e.emitLocalGet(bTagSlot)
		e.emit(OpGT)
		notGt := e.emitJumpPlaceholder(OpJMP_UNLESS)
		e.emitU16(OpUNION_NEW, c.variantInfos["Gt"].tag)
		e.code = append(e.code, 0)
		doneJumps = append(doneJumps, e.emitJumpPlaceholder(OpJMP))
		e.patchJump(notGt)

		if len(v.Fields) == 0 {
			e.emitU16(OpUNION_NEW, c.variantInfos["Eq_"].tag)
			e.code = append(e.code, 0)
		} else {
			resultSlot := scope.allocate("result")
			for i := 0; i < len(v.Fields); i++ {
				e.emitLocalGet(aSlot)
				e.emitU8(OpVARIANT_FIELD, i)
				e.emitLocalGet(bSlot)
				e.emitU8(OpVARIANT_FIELD, i)
				cmpIdx := c.internString("cmp")
				e.emit(OpDISPATCH)
				e.u16("number of distinct strings and names", cmpIdx)
				e.code = append(e.code, 2)
				if i < len(v.Fields)-1 {
					e.emitLocalSet(resultSlot)
					e.emitLocalGet(resultSlot)
					e.emit(OpVARIANT_TAG)
					e.emitInt(int64(c.variantInfos["Eq_"].tag))
					e.emit(OpEQ)
					isEq := e.emitJumpPlaceholder(OpJMP_IF)
					e.emitLocalGet(resultSlot)
					doneJumps = append(doneJumps, e.emitJumpPlaceholder(OpJMP))
					e.patchJump(isEq)
				}
			}
		}

		for _, dj := range doneJumps {
			e.patchJump(dj)
		}
		e.emit(OpRET)
		c.words = append(c.words, BytecodeWord{
			Name: implName, WordID: wordID, Code: e.code,
			LocalCount: scope.count(), NumParams: -1, IsPublic: false,
		})
	}
}

func (c *Compiler) compileDerivedDefault(v ast.Variant) {
	implName := "default$" + v.Name
	wordID := c.wordIDs[implName]
	e := &codeEmitter{}
	e.emit(OpDROP)
	vi := c.variantInfos[v.Name]
	e.emitU16(OpUNION_NEW, vi.tag)
	e.code = append(e.code, 0)
	e.emit(OpRET)
	c.words = append(c.words, BytecodeWord{
		Name: implName, WordID: wordID, Code: e.code, NumParams: -1, IsPublic: false,
	})
}

func copySet(s map[string]bool) map[string]bool {
	c := make(map[string]bool, len(s))
	for k, v := range s {
		c[k] = v
	}
	return c
}

// CompileProgram is the public API: compiles a program to bytecode.
func CompileProgram(program *ast.Program) *BytecodeModule {
	c := NewCompiler()
	return c.Compile(program)
}
