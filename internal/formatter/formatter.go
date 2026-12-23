// Package formatter lays out Clank source canonically.
//
// It works on tokens, not on the syntax tree: every token and comment is
// written back exactly as it was, in the same order and with the author's
// line breaks. Only the whitespace between them changes. That keeps comments
// where they are and string literals (including interpolation) as written.
//
// The rules: 2-space indentation, one blank line between top-level
// declarations and at most one elsewhere, normal operator and comma spacing,
// aligned match arms, sorted import lists, and one parameter per line for
// signatures over 80 characters.
package formatter

import (
	"errors"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/lexer"
	"github.com/dalurness/clank/internal/parser"
	"github.com/dalurness/clank/internal/token"
)

const maxWidth = 80

// ErrUnsafe means the formatted text did not read back as the same program.
// It is a formatter bug; the caller must keep the original source.
var ErrUnsafe = errors.New("formatting would change the program; file left as it was (this is a bug in clank fmt)")

// Format returns the canonical layout of source. It fails when source does
// not parse, or with ErrUnsafe when the result does not parse to the same
// program with the same comments. A file with Windows line endings keeps
// them.
func Format(source string) (string, error) {
	source = strings.TrimPrefix(source, "\xef\xbb\xbf")
	if n := strings.Count(source, "\r\n"); n > 0 && n == strings.Count(source, "\n") {
		out, err := Format(strings.ReplaceAll(source, "\r\n", "\n"))
		return strings.ReplaceAll(out, "\n", "\r\n"), err
	}
	before, err := read(source)
	if err != nil {
		return "", err
	}
	out := layout(before)
	after, err := read(out)
	if err != nil || !sameProgram(before, after) {
		return "", ErrUnsafe
	}
	return out, nil
}

// file is a source file read into the form the layout works on.
type file struct {
	program *ast.Program
	items   []item
}

// item is a token, a whole string literal, or a comment.
type item struct {
	text    string
	tag     token.Tag
	comment bool
	line    int // source line it starts on
	col     int // source column it starts at
	breaks  int // newlines between the previous item and this one
	gap     int // blanks between them when breaks is 0
	pad     int // extra spaces in front, for alignment
}

func (it item) is(text string) bool {
	return !it.comment && it.tag != token.Str && it.text == text
}

func (it item) isOpen() bool  { return it.is("(") || it.is("[") || it.is("{") }
func (it item) isClose() bool { return it.is(")") || it.is("]") || it.is("}") }

// endsValue reports whether an operator after it is binary.
func (it item) endsValue() bool {
	switch it.tag {
	case token.Int, token.Rat, token.Str, token.Bool, token.Ident:
		return !it.comment
	}
	return it.isClose() || it.is("Self")
}

func read(source string) (*file, error) {
	tokens, lexErr := lexer.Lex(source)
	if lexErr != nil {
		return nil, lexErr
	}
	program, parseErr := parser.Parse(tokens)
	if parseErr != nil {
		return nil, parseErr
	}

	lineStart := []int{0}
	for i := 0; i < len(source); i++ {
		if source[i] == '\n' {
			lineStart = append(lineStart, i+1)
		}
	}
	offset := func(line, col int) int { return lineStart[line-1] + col - 1 }

	f := &file{program: program}
	pos := 0
	// readGap turns the text between two tokens into comments, and returns
	// the line breaks and blanks left in front of the next token.
	readGap := func(end int) (breaks, gap int) {
		for pos < end {
			switch source[pos] {
			case '\n':
				breaks++
				gap = 0
			case '#':
				stop := pos
				for stop < end && source[stop] != '\n' {
					stop++
				}
				line := sort.SearchInts(lineStart, pos+1) // count of starts <= pos
				f.items = append(f.items, item{
					text:    strings.TrimRight(source[pos:stop], " \t\r"),
					comment: true,
					line:    line,
					col:     pos - lineStart[line-1] + 1,
					breaks:  breaks,
					gap:     gap,
				})
				breaks, gap = 0, 0
				pos = stop
				continue
			default:
				gap++
			}
			pos++
		}
		return breaks, gap
	}

	for i := 0; i < len(tokens); {
		first := tokens[i]
		if first.Tag == token.EOF {
			break
		}
		next := i + 1
		if first.Tag == token.Str {
			next = skipString(tokens, i)
		}
		last := tokens[next-1]
		start := offset(first.Loc.Line, first.Loc.Col)
		end := offset(last.Loc.EndLine, last.Loc.EndCol)
		breaks, gap := readGap(start)
		f.items = append(f.items, item{
			text:   source[start:end],
			tag:    first.Tag,
			line:   first.Loc.Line,
			col:    first.Loc.Col,
			breaks: breaks,
			gap:    gap,
		})
		pos = end
		i = next
	}
	readGap(len(source))
	return f, nil
}

// skipString returns the index after the string literal starting at i. An
// interpolated string spans many tokens: Str (InterpStart ... InterpEnd Str)*.
func skipString(tokens []token.Token, i int) int {
	i++
	for tokens[i].Tag == token.InterpStart {
		i++
		for tokens[i].Tag != token.InterpEnd {
			if tokens[i].Tag == token.Str {
				i = skipString(tokens, i)
			} else {
				i++
			}
		}
		i += 2 // InterpEnd and the Str that resumes the literal
	}
	return i
}

// ── Layout ──

// line is one output line.
type line struct {
	items  []item
	level  int
	blank  bool // preceded by a blank line
	decl   bool // starts a top-level declaration
	srcCol int
}

func (l line) commentOnly() bool { return l.items[0].comment }

func layout(f *file) string {
	if len(f.items) == 0 {
		return ""
	}
	items := append([]item(nil), f.items...)
	sortImports(items)
	decls := declLines(f.program)
	splitLongSignatures(items, decls)
	lines := splitLines(items, decls)
	indent(lines)
	placeBlankLines(lines)
	alignTrailingComments(lines)

	var b strings.Builder
	for i, l := range lines {
		if l.blank && i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(strings.Repeat("  ", l.level))
		b.WriteString(render(l.items))
		b.WriteByte('\n')
	}
	return b.String()
}

func declLines(program *ast.Program) map[int]bool {
	starts := make(map[int]bool, len(program.TopLevels))
	for _, tl := range program.TopLevels {
		starts[tl.TopLoc().Line] = true
	}
	return starts
}

func splitLines(items []item, decls map[int]bool) []line {
	var lines []line
	depth := 0
	for i, it := range items {
		if i == 0 || it.breaks > 0 || items[i-1].comment {
			lines = append(lines, line{
				blank:  it.breaks > 1,
				decl:   depth == 0 && !it.comment && decls[it.line],
				srcCol: it.col,
			})
		}
		last := &lines[len(lines)-1]
		last.items = append(last.items, it)
		if it.isOpen() {
			depth++
		} else if it.isClose() {
			depth--
		}
	}
	return lines
}

// frame tracks indentation inside one bracket pair, or at the top of a
// declaration. Lines directly inside sit one level below the line holding
// the opening bracket; lines the author indented further sit deeper.
type frame struct {
	outer     int   // level of the line holding the opening bracket
	cols      []int // source columns of the levels in use, shallowest first
	sawMatch  bool  // a `match` here is waiting for its brace
	matchBody bool  // the braces of a match
	arms      []arm
}

// arm locates the `=>` of a match arm.
type arm struct {
	line, arrow, width int
}

// level places a code line that starts at source column col.
func (f *frame) level(col int) int {
	for len(f.cols) > 0 && f.cols[len(f.cols)-1] > col {
		f.cols = f.cols[:len(f.cols)-1]
	}
	if len(f.cols) == 0 || f.cols[len(f.cols)-1] < col {
		f.cols = append(f.cols, col)
	}
	return f.outer + len(f.cols)
}

// commentLevel places a comment that ends the frame rather than leading into
// a code line.
func (f *frame) commentLevel(col int) int {
	n := 0
	for n < len(f.cols) && f.cols[n] <= col {
		n++
	}
	return f.outer + max(n, 1)
}

func indent(lines []line) {
	frames := []*frame{{}}
	pending := 0 // first comment line not placed yet
	inDecl := false

	for i := range lines {
		l := &lines[i]
		if l.commentOnly() {
			continue
		}
		if l.decl {
			placeOuterComments(lines[pending:i], inDecl, frames[0])
			frames = []*frame{{}}
		}
		top := frames[len(frames)-1]
		closes := l.items[0].isClose()
		switch {
		case l.decl:
			l.level = 0
		case closes:
			l.level = top.outer
		default:
			l.level = top.level(l.srcCol)
		}
		if !l.decl {
			for c := pending; c < i; c++ {
				if closes {
					lines[c].level = top.commentLevel(lines[c].srcCol)
				} else {
					lines[c].level = l.level
				}
			}
		}
		pending = i + 1
		inDecl = true

		wantArrow := top.matchBody && l.level == top.outer+1 && !l.items[0].is("fn")
		for j, it := range l.items {
			cur := frames[len(frames)-1]
			switch {
			case it.is("match"):
				cur.sawMatch = true
			case it.isOpen():
				// The brace right after `match` opens a record subject.
				body := it.is("{") && cur.sawMatch && !(j > 0 && l.items[j-1].is("match"))
				if body {
					cur.sawMatch = false
				}
				frames = append(frames, &frame{outer: l.level, matchBody: body})
			case it.isClose():
				alignArms(lines, cur.arms)
				frames = frames[:len(frames)-1]
			case it.is("=>") && wantArrow && cur == top:
				wantArrow = false
				top.arms = append(top.arms, arm{i, j, width(render(l.items[:j]))})
			}
		}
	}
	placeOuterComments(lines[pending:], inDecl, frames[0])
}

// placeOuterComments places comments between declarations. Indented ones
// still belong to the declaration above; the first at the left margin and
// everything after it introduce the next one.
func placeOuterComments(comments []line, inDecl bool, above *frame) {
	for i := range comments {
		if comments[i].srcCol == 1 {
			inDecl = false
		}
		if inDecl {
			comments[i].level = above.commentLevel(comments[i].srcCol)
		} else {
			comments[i].level = 0
		}
	}
}

func alignArms(lines []line, arms []arm) {
	widest := 0
	for _, a := range arms {
		widest = max(widest, a.width)
	}
	for _, a := range arms {
		lines[a.line].items[a.arrow].pad = widest - a.width
	}
}

func placeBlankLines(lines []line) {
	prevDecl := -1
	margin := -1 // first comment at the left margin since the last code line
	for i := range lines {
		l := &lines[i]
		if i > 0 {
			prev := lines[i-1].items
			if prev[len(prev)-1].isOpen() || l.items[0].isClose() {
				l.blank = false
			}
		}
		if l.commentOnly() {
			if l.level == 0 && margin < 0 {
				margin = i
			}
			continue
		}
		if l.decl {
			if margin >= 0 {
				lines[margin].blank = true
			} else if prevDecl < 0 || !(lines[prevDecl].isImport() && l.isImport()) {
				l.blank = true
			}
			prevDecl = i
		}
		margin = -1
	}
	if margin >= 0 {
		lines[margin].blank = true
	}
}

func (l line) isImport() bool {
	return l.items[0].is("use") || l.items[0].is("mod")
}

// alignTrailingComments keeps comments that were aligned on consecutive
// lines aligned after the code in front of them has changed width.
func alignTrailingComments(lines []line) {
	codeWidth := func(l line) int {
		return 2*l.level + width(render(l.items[:len(l.items)-1]))
	}
	for i := 0; i < len(lines); {
		first := lines[i].trailingComment()
		if first == nil {
			i++
			continue
		}
		widest, gap := codeWidth(lines[i]), max(first.gap, 1)
		end := i + 1
		for end < len(lines) {
			c := lines[end].trailingComment()
			if c == nil || c.col != first.col {
				break
			}
			widest = max(widest, codeWidth(lines[end]))
			gap = min(gap, max(c.gap, 1))
			end++
		}
		for ; i < end; i++ {
			lines[i].trailingComment().gap = widest + gap - codeWidth(lines[i])
		}
	}
}

func (l line) trailingComment() *item {
	if n := len(l.items); n > 1 && l.items[n-1].comment {
		return &l.items[n-1]
	}
	return nil
}

// sortImports orders the names in each `use path (...)` list. Lists with
// comments in them are left alone.
func sortImports(items []item) {
	for i := range items {
		if !items[i].is("use") {
			continue
		}
		open := i + 1
		for open < len(items) && items[open].breaks == 0 && !items[open].is("(") {
			open++
		}
		if open == len(items) || !items[open].is("(") {
			continue
		}
		var names [][]item
		current := []item{}
		j, sortable := open+1, true
		for ; j < len(items) && !items[j].is(")"); j++ {
			if items[j].comment {
				sortable = false
			}
			if items[j].is(",") {
				names = append(names, current)
				current = []item{}
			} else {
				current = append(current, items[j])
			}
		}
		names = append(names, current)
		for _, n := range names {
			sortable = sortable && len(n) > 0
		}
		if !sortable {
			continue
		}

		// Line breaks stay with the position, not with the name.
		places := make([]item, len(names))
		for k, n := range names {
			places[k] = n[0]
		}
		sort.SliceStable(names, func(a, b int) bool { return names[a][0].text < names[b][0].text })
		at := open + 1
		for k, n := range names {
			n[0].breaks, n[0].gap, n[0].line, n[0].col = places[k].breaks, places[k].gap, places[k].line, places[k].col
			at += copy(items[at:], n)
			if k < len(names)-1 {
				items[at] = item{text: ",", tag: token.Delim, line: n[0].line, col: n[0].col}
				at++
			}
		}
	}
}

// splitLongSignatures puts each parameter of a definition on its own line
// when the signature does not fit in maxWidth.
func splitLongSignatures(items []item, decls map[int]bool) {
	depth := 0
	for i := range items {
		atDecl := depth == 0 && decls[items[i].line] && !items[i].comment && (i == 0 || items[i].breaks > 0 || items[i-1].comment)
		if items[i].isOpen() {
			depth++
		} else if items[i].isClose() {
			depth--
		}
		if !atDecl {
			continue
		}

		open := i
		if items[open].is("pub") {
			open++
		}
		open += 2 // name, ':'
		if open >= len(items) || !items[open-1].is(":") || !items[open].is("(") {
			continue
		}
		var starts []int // first item of each parameter
		inner, end, closeAt := 0, i+1, -1
		for ; end < len(items) && items[end].breaks == 0 && !items[end].comment; end++ {
			switch it := items[end]; {
			case it.isOpen():
				inner++
				if end == open {
					starts = append(starts, end+1)
				}
			case it.isClose():
				inner--
				if inner == 0 && closeAt < 0 {
					closeAt = end
				}
			case it.is(",") && inner == 1 && closeAt < 0:
				starts = append(starts, end+1)
			}
			if inner == 0 && items[end].is("=") {
				end++
				break
			}
		}
		if closeAt <= open+1 || width(render(items[i:end])) <= maxWidth {
			continue
		}
		for _, s := range starts {
			items[s].breaks, items[s].col = 1, 3
		}
		items[closeAt].breaks = 1
	}
}

// ── Spacing ──

func width(s string) int { return utf8.RuneCountInString(s) }

func render(items []item) string {
	var b strings.Builder
	for i, it := range items {
		if i > 0 {
			b.WriteString(strings.Repeat(" ", spaces(items, i)+it.pad))
		}
		b.WriteString(it.text)
	}
	return b.String()
}

// spacedOps always have a space on both sides.
var spacedOps = map[string]bool{
	"=": true, "->": true, "=>": true, "|>": true, "++": true,
	"==": true, "!=": true, "<=": true, ">=": true, "&&": true, "||": true,
	"|": true, "+": true, "*": true, "/": true, "%": true,
}

// wordOps are keywords that never look like a call when a bracket follows.
var wordOps = map[string]bool{
	"let": true, "in": true, "for": true, "if": true, "then": true,
	"else": true, "match": true, "do": true, "handle": true,
}

// spaces is the number of spaces between items[i-1] and items[i], which sit
// on one line. Where the right answer depends on meaning the tokens do not
// show (`a < b` against `Option<Int>`), it keeps what the author wrote.
func spaces(items []item, i int) int {
	prev, cur := items[i-1], items[i]
	yes := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	switch {
	case cur.comment:
		return max(cur.gap, 1)
	case prev.is("(") || prev.is("[") || cur.is(")") || cur.is("]") || cur.is(","):
		return 0
	case prev.is("{") && cur.is("}"):
		return 0
	case prev.is(",") || prev.is(":"):
		return 1
	case prev.is(".") || cur.is("."):
		return 0
	case prev.is("-"):
		if binary(items, i-1) {
			return 1
		}
		return yes(i == 1 && prev.breaks > 0 && cur.gap > 0)
	case prev.is("!") || prev.is("&"):
		return 0
	case isSpaced(prev) || isSpaced(cur):
		return 1
	case cur.is("-") && binary(items, i):
		return 1
	case prev.is("fn") && cur.is("("):
		return 0
	case prev.tag == token.Keyword && !prev.comment && wordOps[prev.text]:
		return 1
	case cur.is("{") && (prev.is(")") || prev.isVariable()):
		return 1
	case prev.is("}") && (cur.tag == token.Keyword || cur.tag == token.Ident):
		return 1
	}
	return yes(cur.gap > 0)
}

// isVariable tells `match x {` from a refined type, `Int{v > 0}`.
func (it item) isVariable() bool {
	return !it.comment && it.tag == token.Ident && it.text[0] >= 'a'
}

func isSpaced(it item) bool {
	return !it.comment && it.tag != token.Str && spacedOps[it.text]
}

func binary(items []item, i int) bool {
	return i > 0 && items[i-1].endsValue()
}

// ── Safety check ──

// sameProgram reports whether two files hold the same syntax tree and the
// same comments in the same order. Source locations and the order of names
// in an import list may differ.
func sameProgram(a, b *file) bool {
	var ca, cb []string
	for _, it := range a.items {
		if it.comment {
			ca = append(ca, it.text)
		}
	}
	for _, it := range b.items {
		if it.comment {
			cb = append(cb, it.text)
		}
	}
	return reflect.DeepEqual(ca, cb) &&
		sameNode(reflect.ValueOf(withSortedImports(a.program)), reflect.ValueOf(withSortedImports(b.program)))
}

func withSortedImports(p *ast.Program) []ast.TopLevel {
	out := append([]ast.TopLevel(nil), p.TopLevels...)
	for i, tl := range out {
		if d, ok := tl.(ast.TopUseDecl); ok {
			d.Imports = append([]ast.ImportItem(nil), d.Imports...)
			sort.SliceStable(d.Imports, func(i, j int) bool { return d.Imports[i].Name < d.Imports[j].Name })
			out[i] = d
		}
	}
	return out
}

var locType = reflect.TypeOf(token.Loc{})

// sameNode is reflect.DeepEqual without source locations.
func sameNode(a, b reflect.Value) bool {
	if a.IsValid() != b.IsValid() {
		return false
	}
	if !a.IsValid() {
		return true
	}
	if a.Type() != b.Type() {
		return false
	}
	if a.Type() == locType {
		return true
	}
	switch a.Kind() {
	case reflect.Interface, reflect.Pointer:
		return sameNode(a.Elem(), b.Elem())
	case reflect.Struct:
		for i := 0; i < a.NumField(); i++ {
			if !sameNode(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	case reflect.Slice:
		if a.Len() != b.Len() {
			return false
		}
		for i := 0; i < a.Len(); i++ {
			if !sameNode(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	}
	return a.Equal(b)
}
