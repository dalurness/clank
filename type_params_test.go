package clank_test

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestLowercaseTypeNameIsExplained(t *testing.T) {
	for _, c := range []struct{ name, src, want string }{
		{"parameter", "f : (xs: [a]) -> <> Int = len(xs)\nmain : () -> <io> () = print(show(f([1])))\n", "write A"},
		{"in a callback", "f : (g: (Int) -> <> b) -> <> Int = 1\nmain : () -> <io> () = print(\"x\")\n", "write B"},
		{"result", "f : () -> <> int = 1\nmain : () -> <io> () = print(show(f() + 1))\n", "did you mean Int?"},
		{"own type", "type User = User(Str)\nf : (u: user) -> <> Int = 1\nmain : () -> <io> () = print(\"x\")\n", "did you mean User?"},
		{"with arguments", "f : (x: option<Int>) -> <> Int = 1\nmain : () -> <io> () = print(show(f(Some(1))))\n", "did you mean Option?"},
		{"where", "f : (x: A) -> <> Int where Ord a = 1\nmain : () -> <io> () = print(\"x\")\n", "write A"},
		{"word", "f : (x: elem) -> <> Int = 1\nmain : () -> <io> () = print(show(f(1)))\n", "start with an uppercase letter"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, errOut, code := runClank(t, "check", writeTmpFile(t, "prog.clk", c.src))
			all := out + errOut
			if code == 0 || !strings.Contains(all, "E313") || !strings.Contains(all, c.want) {
				t.Fatalf("exit %d, want E313 with %q in:\n%s", code, c.want, all)
			}
			if strings.Count(all, "[E") != 1 {
				t.Errorf("one mistake should give one error:\n%s", all)
			}
		})
	}
}

func TestMessagesUseTheNamesOfTheSignature(t *testing.T) {
	for src, want := range map[string]string{
		"h : (x: B, y: A) -> <> Str = (x, y)\n":          "returns (B, A), expected Str",
		"type A = Mk\ng : (x: [T]) -> <> Int = x(1)\n":   "of type [T]",
		"type A = Mk\ng : () -> <> Int = (fn(x) => x)\n": "returns (B -> B)",
	} {
		out, errOut, _ := runClank(t, "check", writeTmpFile(t, "prog.clk", src))
		if !strings.Contains(out+errOut, want) {
			t.Errorf("want %q in:\n%s%s", want, out, errOut)
		}
	}
}

func TestLowercaseNamesThatStayValid(t *testing.T) {
	expectOutput(t, `
type box<a> = Box(a)
f : (b: box<Int>) -> <> Int = match b { Box(n) => n }
type tag = Tag
g : (x: tag) -> <> Int = 2
older : (p: {age: Int | r}) -> <> {age: Int | r} = {age: p.age + 1, ..p}
main : () -> <io> () = print("${f(Box(1))} ${g(Tag)} ${older({age: 1, name: "x"}).name}")`, "1 2 x")
}

// The tables of the spec are what agents copy signatures from.
func TestSpecShowsUppercaseVariables(t *testing.T) {
	text, err := os.ReadFile("SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	lower := regexp.MustCompile(`<[a-z]\b|\[[a-z]\]|\b[a-z] ->|-> [a-z]\b[^a-z(]`)
	for _, m := range regexp.MustCompile("`[^`\n]*->[^`\n]*`").FindAllString(string(text), -1) {
		if v := lower.FindString(m); v != "" {
			t.Errorf("lowercase variable %q in %s", v, m)
		}
	}
}
