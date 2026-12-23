package formatter

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every program in the repository must format safely and settle in one pass.
// Format itself verifies that the syntax tree and the comments survive.
func TestFormat_EveryRepoFile(t *testing.T) {
	count := 0
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".clk") {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if _, err := read(string(b)); err != nil {
			return nil // deliberately broken fixture
		}
		count++
		once, err := Format(string(b))
		if err != nil {
			t.Errorf("%s: %v", path, err)
			return nil
		}
		twice, err := Format(once)
		if err != nil || twice != once {
			t.Errorf("%s: not idempotent (%v)", path, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count < 50 {
		t.Fatalf("only %d files checked; is the path right?", count)
	}
}

// The files in test/fmt are examples of the canonical style.
func TestFormat_CanonicalFixturesUnchanged(t *testing.T) {
	files, _ := filepath.Glob("../../test/fmt/*.clk")
	if len(files) == 0 {
		t.Fatal("no fixtures")
	}
	for _, path := range files {
		b, _ := os.ReadFile(path)
		got, err := Format(string(b))
		if err != nil {
			t.Fatal(err)
		}
		if got != string(b) {
			t.Errorf("%s changed:\n%s", path, got)
		}
	}
}

func TestFormat_KeepsWindowsLineEndings(t *testing.T) {
	got, err := Format("f : () -> <> Int =\r\n  1+2\r\n\r\n# end\r\n")
	if want := "f : () -> <> Int =\r\n  1 + 2\r\n\r\n# end\r\n"; err != nil || got != want {
		t.Errorf("got %q, %v", got, err)
	}
}
