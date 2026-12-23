package clank_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestShippedProgramsCheck runs `clank check` on every program under
// examples/ and test/ that is meant to work, so a stricter checker cannot
// land while the programs people learn from no longer pass it.
func TestShippedProgramsCheck(t *testing.T) {
	bin := buildClank(t)
	for _, root := range []string{"examples", "test"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".clk" {
				return err
			}
			source, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			src := string(source)
			isProgram := strings.HasPrefix(src, "main :") || strings.Contains(src, "\nmain :")
			if !isProgram || isErrorTest(src) {
				return nil // a library module, or a program the checker must reject
			}
			t.Run(filepath.ToSlash(path), func(t *testing.T) {
				t.Parallel()
				stdout, stderr, _ := runClankBinary(t, bin, "check", path)
				for _, line := range strings.Split(stdout+stderr, "\n") {
					if line = strings.TrimSpace(line); line != "" && line != "ok" && !strings.HasPrefix(line, "[W") {
						t.Error(line)
					}
				}
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestDocumentedProgramsCheck does the same for the complete programs in the
// documents an agent reads first.
func TestDocumentedProgramsCheck(t *testing.T) {
	bin := buildClank(t)
	for _, doc := range []string{"README.md", "SPEC.md"} {
		text, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		for i, block := range strings.Split(string(text), "```") {
			_, src, _ := strings.Cut(block, "\n")
			if i%2 == 0 || !strings.Contains("\n"+src, "\nmain :") {
				continue
			}
			stdout, stderr, code := runClankBinary(t, bin, "check", writeTmpFile(t, "doc.clk", src))
			if code != 0 {
				t.Errorf("%s: a complete program fails check:\n%s\n%s%s", doc, src, stdout, stderr)
			}
		}
	}
}
