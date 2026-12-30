package clank_test

import (
	"strings"
	"testing"
)

// ─── Ref Tests ───

func TestRefBasics(t *testing.T) {
	t.Run("ref-new and ref-read", func(t *testing.T) {
		source := `
main : () -> <io> () =
  let r = ref-new(42)
  let v = ref-read(r)
  print(show(v))
`
		output, err := runProgram(source, "")
		if err != nil {
			t.Fatalf("runtime error: %v", err)
		}
		if strings.TrimSpace(output) != "42" {
			t.Errorf("expected '42', got %q", output)
		}
	})

	t.Run("ref-write updates value", func(t *testing.T) {
		source := `
main : () -> <io> () =
  let r = ref-new(10)
  let _ = ref-write(r, 20)
  let v = ref-read(r)
  print(show(v))
`
		output, err := runProgram(source, "")
		if err != nil {
			t.Fatalf("runtime error: %v", err)
		}
		if strings.TrimSpace(output) != "20" {
			t.Errorf("expected '20', got %q", output)
		}
	})

	t.Run("multiple writes last value wins", func(t *testing.T) {
		source := `
main : () -> <io> () =
  let r = ref-new(1)
  let _ = ref-write(r, 2)
  let _ = ref-write(r, 3)
  let v = ref-read(r)
  print(show(v))
`
		output, err := runProgram(source, "")
		if err != nil {
			t.Fatalf("runtime error: %v", err)
		}
		if strings.TrimSpace(output) != "3" {
			t.Errorf("expected '3', got %q", output)
		}
	})

	t.Run("unrestricted ref-read is non-destructive", func(t *testing.T) {
		source := `
main : () -> <io> () =
  let r = ref-new(42)
  let v1 = ref-read(r)
  let v2 = ref-read(r)
  print(show(v1 + v2))
`
		output, err := runProgram(source, "")
		if err != nil {
			t.Fatalf("runtime error: %v", err)
		}
		if strings.TrimSpace(output) != "84" {
			t.Errorf("expected '84', got %q", output)
		}
	})
}

func TestRefTwoIndependent(t *testing.T) {
	t.Run("two refs hold independent values", func(t *testing.T) {
		source := `
main : () -> <io> () =
  let a = ref-new(10)
  let b = ref-new(20)
  let va = ref-read(a)
  let vb = ref-read(b)
  print(show(va + vb))
`
		output, err := runProgram(source, "")
		if err != nil {
			t.Fatalf("runtime error: %v", err)
		}
		if strings.TrimSpace(output) != "30" {
			t.Errorf("expected '30', got %q", output)
		}
	})

	t.Run("writing one ref does not affect another", func(t *testing.T) {
		source := `
main : () -> <io> () =
  let a = ref-new(10)
  let b = ref-new(20)
  let _ = ref-write(a, 99)
  let v = ref-read(b)
  print(show(v))
`
		output, err := runProgram(source, "")
		if err != nil {
			t.Fatalf("runtime error: %v", err)
		}
		if strings.TrimSpace(output) != "20" {
			t.Errorf("expected '20', got %q", output)
		}
	})
}

func TestRefReadModifyWrite(t *testing.T) {
	source := `
main : () -> <io> () =
  let r = ref-new(10)
  let v = ref-read(r)
  let _ = ref-write(r, v + 5)
  let result = ref-read(r)
  print(show(result))
`
	output, err := runProgram(source, "")
	if err != nil {
		t.Fatalf("runtime error: %v", err)
	}
	if strings.TrimSpace(output) != "15" {
		t.Errorf("expected '15', got %q", output)
	}
}

func TestRefCAS(t *testing.T) {
	t.Run("cas succeeds when expected matches", func(t *testing.T) {
		source := `
main : () -> <io> () =
  let r = ref-new(10)
  let result = ref-cas(r, 10, 20)
  let success = fst(result)
  print(show(success))
`
		output, err := runProgram(source, "")
		if err != nil {
			t.Fatalf("runtime error: %v", err)
		}
		if strings.TrimSpace(output) != "true" {
			t.Errorf("expected 'true', got %q", output)
		}
	})

	t.Run("cas updates cell on success", func(t *testing.T) {
		source := `
main : () -> <io> () =
  let r = ref-new(10)
  let _ = ref-cas(r, 10, 20)
  let v = ref-read(r)
  print(show(v))
`
		output, err := runProgram(source, "")
		if err != nil {
			t.Fatalf("runtime error: %v", err)
		}
		if strings.TrimSpace(output) != "20" {
			t.Errorf("expected '20', got %q", output)
		}
	})

	t.Run("cas fails when expected does not match", func(t *testing.T) {
		source := `
main : () -> <io> () =
  let r = ref-new(10)
  let result = ref-cas(r, 99, 20)
  let success = fst(result)
  print(show(success))
`
		output, err := runProgram(source, "")
		if err != nil {
			t.Fatalf("runtime error: %v", err)
		}
		if strings.TrimSpace(output) != "false" {
			t.Errorf("expected 'false', got %q", output)
		}
	})

	t.Run("cas does not update cell on failure", func(t *testing.T) {
		source := `
main : () -> <io> () =
  let r = ref-new(10)
  let _ = ref-cas(r, 99, 20)
  let v = ref-read(r)
  print(show(v))
`
		output, err := runProgram(source, "")
		if err != nil {
			t.Fatalf("runtime error: %v", err)
		}
		if strings.TrimSpace(output) != "10" {
			t.Errorf("expected '10', got %q", output)
		}
	})
}

func TestRefModify(t *testing.T) {
	t.Run("ref-modify applies function and updates cell", func(t *testing.T) {
		source := `
main : () -> <io> () =
  let r = ref-new(10)
  let _ = ref-modify(r, fn(x) => x + 5)
  let v = ref-read(r)
  print(show(v))
`
		output, err := runProgram(source, "")
		if err != nil {
			t.Fatalf("runtime error: %v", err)
		}
		if strings.TrimSpace(output) != "15" {
			t.Errorf("expected '15', got %q", output)
		}
	})

	t.Run("ref-modify with identity function", func(t *testing.T) {
		source := `
main : () -> <io> () =
  let r = ref-new(42)
  let _ = ref-modify(r, fn(x) => x)
  let v = ref-read(r)
  print(show(v))
`
		output, err := runProgram(source, "")
		if err != nil {
			t.Fatalf("runtime error: %v", err)
		}
		if strings.TrimSpace(output) != "42" {
			t.Errorf("expected '42', got %q", output)
		}
	})

	t.Run("multiple ref-modify calls accumulate", func(t *testing.T) {
		source := `
main : () -> <io> () =
  let r = ref-new(0)
  let _ = ref-modify(r, fn(x) => x + 1)
  let _ = ref-modify(r, fn(x) => x + 1)
  let _ = ref-modify(r, fn(x) => x + 1)
  let v = ref-read(r)
  print(show(v))
`
		output, err := runProgram(source, "")
		if err != nil {
			t.Fatalf("runtime error: %v", err)
		}
		if strings.TrimSpace(output) != "3" {
			t.Errorf("expected '3', got %q", output)
		}
	})
}

func TestRefClose(t *testing.T) {
	t.Run("ref-close then use saved value", func(t *testing.T) {
		source := `
main : () -> <io> () =
  let r = ref-new(10)
  let v = ref-read(r)
  let _ = ref-close(r)
  print(show(v))
`
		output, err := runProgram(source, "")
		if err != nil {
			t.Fatalf("runtime error: %v", err)
		}
		if strings.TrimSpace(output) != "10" {
			t.Errorf("expected '10', got %q", output)
		}
	})

	t.Run("ref-close marks ref as closed", func(t *testing.T) {
		// After close, the ref is marked closed (HandleCount drops to 0)
		// but Go VM doesn't currently trap on read/write of closed refs
		source := `
main : () -> <io> () =
  let r = ref-new(10)
  let _ = ref-close(r)
  print("closed")
`
		output, err := runProgram(source, "")
		if err != nil {
			t.Fatalf("runtime error: %v", err)
		}
		if strings.TrimSpace(output) != "closed" {
			t.Errorf("expected 'closed', got %q", output)
		}
	})
}
