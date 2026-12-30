package compiler

import "strings"

// builtinArity is how many arguments each builtin takes. A call with fewer
// builds a partial application, as for the program's own functions. A test
// keeps it in step with the types the checker gives them.
var builtinArity = parseArities(
	"check-cancel cli.args dt.now dt.unix dt.unix-ms dict.new env.all io.stdin-lines is-cancelled iter.empty retry srv.new task-yield",

	`dict.keys dict.len dict.of dict.pairs dict.vals eprint show$Dict clone$Dict fs.stat fs.walk hash.sha256 http.req json.pretty json.type
	math.round path.base path.dir path.ext str.b64 str.unb64 str.url-dec str.url-enc
	assert atomically await channel cli.parse cli.req close-receiver close-sender
	col.enum col.flat col.max col.min col.prod col.rev col.sort col.sum col.uniq col.unzip
	csv.dec csv.decf csv.enc csv.hdr csv.maps csv.rows
	dt.day dt.from dt.hr dt.iso dt.min dt.ms dt.sec dt.to env.get env.has
	fs.exists fs.ls fs.mkdir fs.read fs.rm fs.stream-lines fst head
	http.del http.get http.set-timeout http.stream-lines
	collect drain iter-close iter-next iter-of iter-recv iter.collect iter.count iter.cycle iter.dedup iter.drain
	iter.enumerate iter.first iter.generate iter.last iter.max iter.min iter.of iter.once
	iter.repeat iter.sum json.dec json.enc json.keys len
	log.debug log.error log.info log.json log.level log.trace log.warn
	math.abs math.ceil math.floor math.sqrt negate next not print
	proc.exit proc.sh proc.stream recv recv-opt ref-close ref-new ref-read rev select-wait
	shield show sleep snd spawn srv.stop str.chars str.chr str.int str.len str.lines str.lo
	str.ord str.rat str.rev str.trim str.up str.words tail task-group trim try-recv
	tvar-new tvar-read tvar-take`,

	`with-timeout col.count-by col.sort-by dict.del dict.filter dict.get dict.has dict.map-vals dict.merge
	fs.append fs.cp fs.mv eq$Dict json.del math.pow path.join rand.int str.fixed
	add assert-eq cat cli.def cli.flag cli.get cli.pos
	col.all col.any col.chunk col.count col.drop col.find col.flatmap col.group col.intersperse
	col.nth col.rep col.sortby col.take col.win col.zip concat cons csv.encf csv.opts div
	dt.add dt.fmt dt.parse dt.sub dt.tz env.set eq filter flat-map fs.write get gt gte
	http.post http.put iter-new iter-range iter.all iter.any iter.chain iter.chunk iter.drop
	iter.drop-while iter.each iter.filter iter.find iter.flatmap iter.intersperse iter.join
	iter.map iter.nth iter.range iter.take iter.take-while iter.unfold iter.window iter.zip
	join json.as json.get json.merge json.or log.ctx lt lte map math.max math.min mod mul neq
	or-else proc.run range ref-modify ref-swap ref-write rx.find rx.groups rx.groups-all rx.ok
	rx.split send split srv.json srv.mw srv.res srv.start str.cat str.get str.has str.idx
	str.join str.pfx str.ridx str.sfx str.split sub tuple.get tvar-put tvar-write zip`,

	`dict.get-or dict.set par-map
	cli.opt cli.switch col.scan fold iter.fold iter.scan json.set ref-cas rx.replace
	srv.del srv.get srv.hdr srv.post srv.put str.lpad str.pad str.rep str.rep1 str.slc`,

	`dict.update`,
)

// parseArities maps every name in the i-th list to i.
func parseArities(lists ...string) map[string]int {
	arity := make(map[string]int)
	for n, names := range lists {
		for _, name := range strings.Fields(names) {
			arity[name] = n
		}
	}
	return arity
}

var vmBuiltinArity = func() map[int]int {
	arity := make(map[int]int)
	for name, id := range vmBuiltins {
		if n, ok := builtinArity[name]; ok {
			arity[id] = n
		}
	}
	return arity
}()

// BuiltinArity reports how many arguments the VM builtin with this word ID
// takes, if that is known.
func BuiltinArity(wordID int) (int, bool) {
	n, ok := vmBuiltinArity[wordID]
	return n, ok
}

// BuiltinWord gives the word ID and arity of a builtin the VM implements.
func BuiltinWord(name string) (wordID, arity int, ok bool) {
	wordID, ok = vmBuiltins[name]
	return wordID, builtinArity[name], ok
}

// isBuiltinName reports whether name is a builtin function.
func isBuiltinName(name string) bool {
	if _, ok := builtinOps[name]; ok {
		return true
	}
	_, ok := vmBuiltins[name]
	return ok
}

// takesExactly reports whether a call to a builtin with n arguments is
// neither a partial nor an over-application, as far as is known.
func takesExactly(name string, n int) bool {
	want, known := builtinArity[name]
	return !known || want == n
}
