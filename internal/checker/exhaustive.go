package checker

import (
	"fmt"
	"sort"
	"strings"

	"github.com/dalurness/clank/internal/ast"
)

// ── Match exhaustiveness ──
//
// A match is a matrix of patterns, one row per arm. missingRows returns
// example rows no arm covers, by splitting the first column on the
// constructors that occur in it and recursing (Maranget, "Warnings for
// pattern matching"). The patterns themselves say which shape a column has,
// so types are needed only to pick between variant types that share a
// constructor name.

// codeNonExhaustive reports a match with values no arm covers.
const codeNonExhaustive = "E308"

// maxMatchSteps bounds the search, which is exponential for adversarial
// patterns. Past it the match is assumed exhaustive; the VM still stops the
// program if a value reaches the end of the arms.
const maxMatchSteps = 20000

type matchChecker struct {
	registry map[string][]string // type name → variant names
	subject  string              // the subject's type name, "" if unknown
	steps    int
}

// checkMatchExhaustiveness reports a match some value could fall through.
// It stays silent when the arms' shapes cannot come from one static type
// (a list arm next to a record arm over an Any subject).
func checkMatchExhaustiveness(
	expr ast.ExprMatch,
	subjectType Type,
	registry map[string][]string,
	errors *[]TypeError,
) {
	mc := &matchChecker{registry: registry}
	if b, ok := subjectType.(TBorrow); ok {
		subjectType = b.Inner
	}
	if g, ok := subjectType.(TGeneric); ok {
		mc.subject = g.Name
	}
	var rows [][]ast.Pattern
	guarded := false
	for _, arm := range expr.Arms {
		if arm.Guard != nil {
			guarded = true // the guard may be false, so the arm covers nothing
			continue
		}
		rows = append(rows, []ast.Pattern{arm.Pattern})
	}
	if v, ok := expr.Subject.(ast.ExprVar); ok && v.Name == "__for_elem" {
		// `for [name, age] in csv.rows(text)`: only the data can say how long
		// the lists are, so the VM checks that.
		rows[0][0] = withoutListPatterns(rows[0][0])
	}
	missing := mc.missingRows(rows, 1, true)
	if len(missing) == 0 || mc.steps > maxMatchSteps {
		return
	}
	examples := make([]string, len(missing))
	for i, m := range missing {
		examples[i] = m[0]
	}
	if len(examples) == 1 && examples[0] == "_" {
		examples[0] = "a wildcard '_' arm for every other value"
	}
	hint := "add an arm for it, or a wildcard '_'"
	if guarded {
		hint = "an arm with 'if' covers nothing, since its condition may be false; add an arm without one, or a wildcard '_'"
	} else if len(expr.Arms) == 1 {
		hint = "a single pattern must fit every value; use match with more arms or a wildcard '_'"
	} else if strings.HasPrefix(examples[0], "a wildcard") {
		hint = "literal patterns never cover a whole type"
	}
	*errors = append(*errors, TypeError{
		Code:     codeNonExhaustive,
		Message:  fmt.Sprintf("non-exhaustive match: missing %s (%s)", strings.Join(examples, ", "), hint),
		Location: expr.Loc,
	})
}

// missingRows returns rendered example rows of width n that no row covers.
// With all set it returns one per uncovered constructor of the first
// column; otherwise it stops at the first.
func (mc *matchChecker) missingRows(rows [][]ast.Pattern, n int, all bool) [][]string {
	if mc.steps++; mc.steps > maxMatchSteps {
		return nil
	}
	if n == 0 {
		if len(rows) == 0 {
			return [][]string{{}}
		}
		return nil
	}

	rows = mc.splitAlternatives(rows)
	kind := columnKind(rows)
	subject := mc.subject
	mc.subject = "" // applies to the outermost column only

	// split runs one constructor's sub-matrix and rebuilds the examples.
	var missing [][]string
	split := func(arity int, expand func(ast.Pattern) ([]ast.Pattern, bool), render func([]string) string) bool {
		var sub [][]ast.Pattern
		for _, row := range rows {
			cols, ok := expand(row[0])
			if irrefutableHead(row[0]) {
				cols, ok = wildcards(arity), true
			}
			if ok {
				sub = append(sub, append(append([]ast.Pattern{}, cols...), row[1:]...))
			}
		}
		for _, m := range mc.missingRows(sub, arity+n-1, false) {
			missing = append(missing, append([]string{render(m[:arity])}, m[arity:]...))
		}
		return len(missing) > 0 && !all
	}

	switch kind {
	case patKindVariant:
		names, known := mc.variantsFor(rows, subject)
		if !known {
			return nil
		}
		for _, name := range names {
			arity := 0
			for _, row := range rows {
				if p, ok := row[0].(ast.PatVariant); ok && p.Name == name && len(p.Args) > arity {
					arity = len(p.Args)
				}
			}
			if split(arity, func(pat ast.Pattern) ([]ast.Pattern, bool) {
				p, ok := pat.(ast.PatVariant)
				if !ok || p.Name != name {
					return nil, false
				}
				return padWildcards(p.Args, arity), true
			}, func(args []string) string {
				if arity == 0 {
					return name
				}
				return name + "(" + strings.Join(args, ", ") + ")"
			}) {
				return missing
			}
		}
		return missing

	case patKindBool:
		for _, val := range []bool{true, false} {
			if split(0, func(pat ast.Pattern) ([]ast.Pattern, bool) {
				p, ok := pat.(ast.PatLiteral)
				if !ok {
					return nil, false
				}
				b, ok := p.Value.(ast.LitBool)
				return nil, ok && b.Value == val
			}, func([]string) string { return fmt.Sprint(val) }) {
				return missing
			}
		}
		return missing

	case patKindUnit:
		split(0, func(ast.Pattern) ([]ast.Pattern, bool) { return nil, true }, func([]string) string { return "()" })
		return missing

	case patKindTuple:
		arity := 0
		for _, row := range rows {
			if p, ok := row[0].(ast.PatTuple); ok && len(p.Elements) > arity {
				arity = len(p.Elements)
			}
		}
		split(arity, func(pat ast.Pattern) ([]ast.Pattern, bool) {
			p, ok := pat.(ast.PatTuple)
			return padWildcards(p.Elements, arity), ok
		}, func(els []string) string { return "(" + strings.Join(els, ", ") + ")" })
		return missing

	case patKindRecord:
		seen := make(map[string]bool)
		var fields []string
		for _, row := range rows {
			if p, ok := row[0].(ast.PatRecord); ok {
				for _, f := range p.Fields {
					if !seen[f.Name] {
						seen[f.Name] = true
						fields = append(fields, f.Name)
					}
				}
			}
		}
		sort.Strings(fields)
		split(len(fields), func(pat ast.Pattern) ([]ast.Pattern, bool) {
			p, ok := pat.(ast.PatRecord)
			if !ok {
				return nil, false
			}
			cols := wildcards(len(fields))
			for i, name := range fields {
				for _, f := range p.Fields {
					if f.Name == name && f.Pattern != nil {
						cols[i] = f.Pattern
					}
				}
			}
			return cols, true
		}, func(vals []string) string {
			parts := make([]string, len(fields))
			for i, name := range fields {
				parts[i] = name + ": " + vals[i]
			}
			return "{" + strings.Join(parts, ", ") + "}"
		})
		return missing

	case patKindList:
		// Lists of length < open are split one length at a time. Longer ones
		// all behave alike: only a rest arm can match them, looking at up to
		// `prefix` leading and `suffix` trailing elements.
		fixed, prefix, suffix := 0, 0, 0
		for _, row := range rows {
			p, ok := row[0].(ast.PatList)
			if !ok {
				continue
			}
			if !p.HasRest {
				fixed = max(fixed, len(p.Elements)+1)
				continue
			}
			prefix = max(prefix, p.RestIndex)
			suffix = max(suffix, len(p.Elements)-p.RestIndex)
		}
		open := max(fixed, prefix+suffix)
		for length := 0; length < open; length++ {
			if split(length, func(pat ast.Pattern) ([]ast.Pattern, bool) {
				p, ok := pat.(ast.PatList)
				if !ok || (!p.HasRest && len(p.Elements) != length) || len(p.Elements) > length {
					return nil, false
				}
				if !p.HasRest {
					return p.Elements, true
				}
				return listColumns(p, p.RestIndex, length-p.RestIndex), true
			}, func(els []string) string { return "[" + strings.Join(els, ", ") + "]" }) {
				return missing
			}
		}
		split(prefix+suffix, func(pat ast.Pattern) ([]ast.Pattern, bool) {
			p, ok := pat.(ast.PatList)
			if !ok || !p.HasRest {
				return nil, false
			}
			return listColumns(p, prefix, suffix), true
		}, func(els []string) string {
			// `open` elements are needed before this case applies.
			parts := append([]string{}, els[:prefix]...)
			for i := prefix + suffix; i < open; i++ {
				parts = append(parts, "_")
			}
			parts = append(append(parts, ".._"), els[prefix:]...)
			return "[" + strings.Join(parts, ", ") + "]"
		})
		return missing
	}

	// No constructor in this column, or infinitely many: only rows starting
	// with a wildcard cover the values the others do not name.
	var rest [][]ast.Pattern
	for _, row := range rows {
		if irrefutableHead(row[0]) {
			rest = append(rest, row[1:])
		}
	}
	if kind == patKindMixed {
		return nil
	}
	for _, m := range mc.missingRows(rest, n-1, false) {
		missing = append(missing, append([]string{"_"}, m...))
	}
	return missing
}

// splitAlternatives gives each alternative at the head of a row a row of its
// own.
func (mc *matchChecker) splitAlternatives(rows [][]ast.Pattern) [][]ast.Pattern {
	var out [][]ast.Pattern
	var add func(head ast.Pattern, rest []ast.Pattern)
	add = func(head ast.Pattern, rest []ast.Pattern) {
		if or, ok := head.(ast.PatOr); ok {
			mc.steps += len(or.Alts)
			for _, alt := range or.Alts {
				add(alt, rest)
			}
			return
		}
		out = append(out, append([]ast.Pattern{head}, rest...))
	}
	for _, row := range rows {
		if mc.steps > maxMatchSteps {
			return nil
		}
		add(row[0], row[1:])
	}
	return out
}

// variantsFor picks the variant type the constructors in the first column
// belong to: the subject's own type if it declares them, else any type that
// does, preferring one whose variants are all named. known is false when no
// single type has them all (an aliased or unresolved import).
func (mc *matchChecker) variantsFor(rows [][]ast.Pattern, subject string) (names []string, known bool) {
	used := make(map[string]bool)
	for _, row := range rows {
		if p, ok := row[0].(ast.PatVariant); ok {
			used[p.Name] = true
		}
	}
	declares := func(variants []string) bool {
		n := 0
		for _, v := range variants {
			if used[v] {
				n++
			}
		}
		return n == len(used)
	}
	if v := mc.registry[subject]; declares(v) {
		return v, true
	}
	for _, v := range mc.registry {
		if declares(v) && (!known || len(v) < len(names) || (len(v) == len(names) && strings.Join(v, " ") < strings.Join(names, " "))) {
			names, known = v, true
		}
	}
	return names, known
}

type patKind int

const (
	patKindNone    patKind = iota // only wildcards and variables
	patKindMixed                  // shapes no single static type has
	patKindLiteral                // Int, Rat or Str literals
	patKindBool
	patKindUnit
	patKindVariant
	patKindTuple
	patKindRecord
	patKindList
)

func columnKind(rows [][]ast.Pattern) patKind {
	kind := patKindNone
	for _, row := range rows {
		k := patKindNone
		switch p := row[0].(type) {
		case ast.PatLiteral:
			switch p.Value.(type) {
			case ast.LitBool:
				k = patKindBool
			case ast.LitUnit:
				k = patKindUnit
			default:
				k = patKindLiteral
			}
		case ast.PatVariant:
			k = patKindVariant
		case ast.PatTuple:
			k = patKindTuple
		case ast.PatRecord:
			k = patKindRecord
		case ast.PatList:
			k = patKindList
		}
		if k == patKindNone {
			continue
		}
		if kind != patKindNone && kind != k {
			return patKindMixed
		}
		kind = k
	}
	return kind
}

func irrefutableHead(pat ast.Pattern) bool {
	switch pat.(type) {
	case ast.PatWildcard, ast.PatVar:
		return true
	}
	return false
}

func wildcards(n int) []ast.Pattern { return padWildcards(nil, n) }

func padWildcards(pats []ast.Pattern, n int) []ast.Pattern {
	out := append(make([]ast.Pattern, 0, n), pats...)
	for len(out) < n {
		out = append(out, ast.PatWildcard{})
	}
	return out
}

// listColumns lays a rest pattern out over its first `prefix` and last
// `suffix` elements, with wildcards where it does not look.
func listColumns(p ast.PatList, prefix, suffix int) []ast.Pattern {
	cols := wildcards(prefix + suffix)
	copy(cols, p.Elements[:p.RestIndex])
	tail := p.Elements[p.RestIndex:]
	copy(cols[len(cols)-len(tail):], tail)
	return cols
}

// withoutListPatterns replaces list patterns by wildcards.
func withoutListPatterns(pat ast.Pattern) ast.Pattern {
	switch p := pat.(type) {
	case ast.PatList:
		return ast.PatWildcard{Loc: p.Loc}
	case ast.PatOr:
		alts := make([]ast.Pattern, len(p.Alts))
		for i, alt := range p.Alts {
			alts[i] = withoutListPatterns(alt)
		}
		p.Alts = alts
		return p
	case ast.PatTuple:
		elems := make([]ast.Pattern, len(p.Elements))
		for i, el := range p.Elements {
			elems[i] = withoutListPatterns(el)
		}
		p.Elements = elems
		return p
	}
	return pat
}
