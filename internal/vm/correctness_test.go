package vm

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/compiler"
	"github.com/dalurness/clank/internal/desugar"
	"github.com/dalurness/clank/internal/lexer"
	"github.com/dalurness/clank/internal/parser"
)

const testTypes = `type Option<A> = Some(A) | None
type Ordering = Lt | Eq_ | Gt
type Level = Low | Mid(Int) | High deriving (Ord)
type Plain = P1 | P2
`

// evalSrc runs `body` as the body of main and returns its shown value.
func evalSrc(t *testing.T, body string) (string, error) {
	t.Helper()
	tokens, lexErr := lexer.Lex(testTypes + "main : () -> <> Int =\n" + body + "\n")
	if lexErr != nil {
		t.Fatalf("lex: %s", lexErr.Message)
	}
	prog, parseErr := parser.Parse(tokens)
	if parseErr != nil {
		t.Fatalf("parse: %s", parseErr.Message)
	}
	for i, tl := range prog.TopLevels {
		if d, ok := tl.(ast.TopDefinition); ok {
			d.Body = desugar.Desugar(d.Body)
			prog.TopLevels[i] = d
		}
	}
	result, _, err := Execute(compiler.CompileProgram(prog))
	if err != nil {
		return "", err
	}
	return ValueToString(*result), nil
}

func checkValues(t *testing.T, cases [][2]string) {
	t.Helper()
	for _, c := range cases {
		got, err := evalSrc(t, c[0])
		if err != nil {
			t.Errorf("%s: unexpected error: %v", c[0], err)
		} else if got != c[1] {
			t.Errorf("%s: got %s, want %s", c[0], got, c[1])
		}
	}
}

func checkTraps(t *testing.T, cases [][3]string) {
	t.Helper()
	for _, c := range cases {
		got, err := evalSrc(t, c[0])
		var trap *VMTrap
		if !errors.As(err, &trap) {
			t.Errorf("%s: got %q (err %v), want trap %s", c[0], got, err, c[1])
			continue
		}
		if trap.Code != c[1] || !strings.Contains(trap.Message, c[2]) {
			t.Errorf("%s: got [%s] %s, want [%s] containing %q", c[0], trap.Code, trap.Message, c[1], c[2])
		}
	}
}

func TestIntIsExact64Bit(t *testing.T) {
	checkValues(t, [][2]string{
		{"255", "255"},
		{"65536", "65536"},
		{"4294967295", "4294967295"},
		{"4294967296", "4294967296"},
		{"5000000000", "5000000000"},
		{"9223372036854775807", "9223372036854775807"},
		{"-9223372036854775808", "-9223372036854775808"},
		{"9007199254740993 + 0", "9007199254740993"},
		{"9007199254740993 - 1", "9007199254740992"},
		{"3037000499 * 3037000499", "9223372030926249001"},
		{"4611686018427387904 * -2", "-9223372036854775808"},
		{"9223372036854775806 / 2", "4611686018427387903"},
		{"9223372036854775807 % 10", "7"},
		{"-7 / 2", "-3"},
		{"-7 % 3", "-1"},
		{"0 * -5", "0"},
		{"1 + 0.5", "1.5"},
		{"5.5 % 2.0", "1.5"},
		{"5.5 % 0.5", "0.0"},
		{"match 5000000000 { 5000000000 => 1, _ => 0 }", "1"},
		{"match 705032704 { 5000000000 => 1, _ => 0 }", "0"},
	})
}

func TestIntOverflowTraps(t *testing.T) {
	checkTraps(t, [][3]string{
		{"9223372036854775807 + 1", "E003", "integer overflow: 9223372036854775807 + 1"},
		{"-9223372036854775808 + -1", "E003", "integer overflow"},
		{"-9223372036854775808 - 1", "E003", "integer overflow"},
		{"0 - -9223372036854775808", "E003", "integer overflow"},
		{"4611686018427387904 * 2", "E003", "integer overflow"},
		{"4294967296 * 4294967296", "E003", "integer overflow"},
		{"-9223372036854775808 / -1", "E003", "integer overflow"},
		{"negate(-9223372036854775808)", "E003", "integer overflow"},
		{"math.abs(-9223372036854775808)", "E003", "integer overflow"},
		{"col.sum([9223372036854775807, 1])", "E003", "integer overflow"},
		{"col.prod([4294967296, 4294967296])", "E003", "integer overflow"},
		{"iter.sum(iter.of([9223372036854775807, 1]))", "E003", "integer overflow"},
		{"1 / 0", "E003", "division by zero"},
		{"1 % 0", "E003", "division by zero"},
		{`"x" / 2`, "E002", "Str / Int"},
		{`1 + "x"`, "E002", "Int + Str"},
	})
}

func TestSumsAndProductsKeepDecimals(t *testing.T) {
	checkValues(t, [][2]string{
		{"col.sum([])", "0"},
		{"col.sum([1, 2, 3])", "6"},
		{"col.sum([1.5, 2])", "3.5"},
		{"col.prod([1.5, 2])", "3.0"},
		{"iter.sum(iter.of([1.2, 2.3]))", "3.5"},
	})
	checkTraps(t, [][3]string{{`col.sum(["a"])`, "E002", "expected numeric type"}})
}

func TestComparison(t *testing.T) {
	checkValues(t, [][2]string{
		{`"b" < "a"`, "false"},
		{`"a" < "b"`, "true"},
		{`"a" >= "a"`, "true"},
		{`"10" < "9"`, "true"},
		{"9 < 10", "true"},
		{"false < true", "true"},
		{`(1, "b") > (1, "a")`, "true"},
		{"[1, 2] < [1, 3]", "true"},
		{"[1] < [1, 0]", "true"},
		{"{a: 1, b: 2} < {b: 1, a: 2}", "true"},
		{"1 < 1.5", "true"},
		{"2 > 1.5", "true"},
		{"1 <= 1.0", "true"},
		{"1 == 1.0", "true"},
		{"-1 > -1.5", "true"},
		{"9007199254740993 > 9007199254740992.0", "true"},
		{"9007199254740993 == 9007199254740992.0", "false"},
		{"9007199254740993 > 9007199254740992", "true"},
		{"Low < High", "true"},
		{"Mid(10) > Mid(9)", "true"},
		{"(Mid(2), 1) < (Mid(10), 0)", "true"},
		{"cmp(10, 9)", "Gt"},
		{"cmp(-1, -2)", "Gt"},
		{`cmp("a", "a")`, "Eq_"},
		{"cmp(false, true)", "Lt"},
		{"cmp((1, 2), (1, 10))", "Lt"},
		{"cmp([10], [9])", "Gt"},
		{"cmp({a: 10}, {a: 9})", "Gt"},
		{"math.max(9007199254740993, 9007199254740992)", "9007199254740993"},
		{"math.floor(9007199254740993)", "9007199254740993"},
	})
	checkTraps(t, [][3]string{
		{`"a" < 1`, "E002", "cannot compare Str with Int"},
		{"(1, 2) < [1, 2]", "E002", "cannot compare Tuple with List"},
		{"P1 < P2", "E212", "no impl of 'cmp' for variant 'P1'"},
		{"len < head", "E002", "no order"},
		{"math.floor(1000000000000000000000.0)", "E003", "does not fit in Int"},
	})
}

func TestSortMinMax(t *testing.T) {
	checkValues(t, [][2]string{
		{`col.sort([(2, "a"), (1, "b"), (1, "a")])`, "[(1, a), (1, b), (2, a)]"},
		{"col.sort([10, 9, 1.5])", "[1.5, 9, 10]"},
		{"col.sort([true, false])", "[false, true]"},
		{"col.sort([High, Mid(2), Mid(1), Low])", "[Low, Mid(1), Mid(2), High]"},
		{`col.max([(1, "a"), (2, "b")])`, "(2, b)"},
		{`col.min([(1, "b"), (1, "a")])`, "(1, a)"},
		{`iter.max(iter.of(["b", "c", "a"]))`, "Some(c)"},
		{"iter.min(iter.of([(2, 1), (1, 2)]))", "Some((1, 2))"},
		{"iter.min(iter.of([]))", "None"},
		{`col.sortby(["b", "a"], fn(a, b) => cmp(a, b))`, "[a, b]"},
		{"col.sortby([2.5, 2.1], fn(a, b) => a - b)", "[2.1, 2.5]"},
	})
	checkTraps(t, [][3]string{
		{`col.sort([1, "a"])`, "E002", "cannot compare"},
		{`col.max([1, "a"])`, "E002", "cannot compare"},
		{`iter.min(iter.of([1, "a"]))`, "E002", "cannot compare"},
		{"col.sortby([2, 1], fn(a, b) => a < b)", "E002", "must return Int or Ordering"},
	})
}

func TestMatchWithoutAMatchingArmTraps(t *testing.T) {
	checkTraps(t, [][3]string{
		{"match 3 { 1 => 10, 2 => 20 }", "E023", "no match arm matches the value 3"},
		{`match "z" { "a" => 1 }`, "E023", "z"},
		{"match P2 { P1 => 1 }", "E023", "P2"},
		{"match [1, 2] { [] => 0, [x] => x }", "E023", "[1, 2]"},
		{"match (1, 2) { (0, x) => x }", "E023", "(1, 2)"},
		{`match json.dec("[1]") { (a, _) => a }`, "E023", "[1]"},
		{"{ let (a, 1) = (5, 2)\n a }", "E023", "(5, 2)"},
		{"(fn(m) => match m { Some(1) => 1, None => 0 })(Some(2))", "E023", "Some(2)"},
		{"match 1 { Nope => 1, _ => 2 }", "E010", "unknown variant 'Nope'"},
	})
	checkValues(t, [][2]string{
		{"match 3 { 1 => 10, x => x }", "3"},
		{"match (1, 2) { (a, b) => a + b }", "3"},
		{"match 1 { _ => 5, 1 => 6 }", "5"},
		{"{ let (a, [b, ..c]) = (1, [2, 3])\n (a, b, c) }", "(1, 2, [3])"},
		{"{ let {a, b: Some(x) | rest} = {a: 1, b: Some(2), c: 3}\n (a, x, rest) }", "(1, 2, {c: 3})"},
	})
}

func TestMatchFailureNamesTheMatchLine(t *testing.T) {
	_, err := evalSrc(t, "{\n  let x = 1\n  let y = match x {\n    2 => 0\n    3 => 0\n  }\n  y\n}")
	var trap *VMTrap
	if !errors.As(err, &trap) {
		t.Fatalf("want a trap, got %v", err)
	}
	if want := strings.Count(testTypes, "\n") + 4; trap.Loc.Line != want {
		t.Errorf("trap at line %d, want %d", trap.Loc.Line, want)
	}
}

func TestLargePrograms(t *testing.T) {
	seq := func(n int, item func(i int) string, sep string) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = item(i)
		}
		return strings.Join(parts, sep)
	}
	ints := func(n int) string { return seq(n, func(i int) string { return fmt.Sprint(i) }, ", ") }
	strs := func(n int) string {
		return seq(n, func(i int) string { return fmt.Sprintf("%q", fmt.Sprint("s", i)) }, ", ")
	}
	lets := seq(300, func(i int) string { return fmt.Sprintf("let v%d = %d", i, i) }, "\n")

	for _, c := range []struct{ name, body, want string }{
		{"300 element list", "len([" + ints(300) + "])", "300"},
		{"list order", "get([" + ints(300) + "], 299)", "299"},
		{"70000 strings", "get([" + strs(70000) + "], 69999)", "s69999"},
		{"branch over 64 KiB", "if 1 > 2 then len([" + ints(40000) + "]) else 7", "7"},
		{"handler over 64 KiB", "handle (fn() => { let n = len([" + ints(40000) + "])\n raise(\"x\") })() { return r -> 0, raise m resume _ -> 8 }", "8"},
		{"300 locals", "{\n" + lets + "\n(v0, v255, v256, v299) }", "(0, 255, 256, 299)"},
		{"300 element list pattern", "match [" + ints(300) + "] { [" + seq(300, func(int) string { return "_" }, ", ") + "] => 1, _ => 0 }", "1"},
	} {
		got, err := evalSrc(t, c.body)
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v; want %s", c.name, got, err, c.want)
		}
	}
	checkTraps(t, [][3]string{
		{"(" + ints(300) + ")", "E024", "number of tuple elements is 300, the limit is 255"},
		{"{" + seq(300, func(i int) string { return fmt.Sprintf("f%d: 1", i) }, ", ") + "}", "E024", "record fields"},
	})
}

func TestJsonNumbersAreExact(t *testing.T) {
	checkValues(t, [][2]string{
		{`json.dec("9007199254740993")`, "9007199254740993"},
		{`json.dec("-9223372036854775808")`, "-9223372036854775808"},
		{`json.enc(json.dec("{\"id\": 9223372036854775807}"))`, `{"id":9223372036854775807}`},
		{`json.dec("[1.0, 1.5, 1e3, 18446744073709551616]")`, "[1.0, 1.5, 1000.0, 18446744073709552000.0]"},
	})
	checkTraps(t, [][3]string{
		{`json.dec("[1] x")`, "E901", "after top-level value"},
		{`json.dec("1e999")`, "E901", "out of range"},
	})
}
