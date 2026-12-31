package pkg

import "testing"

func TestInitialClank(t *testing.T) {
	for in, want := range map[string]string{
		"0.5.0": "0.5.0", "v1.2.3": "1.2.3", "dev": "", "": "", "not-a-version": "", "v0.4.0-rc1": "",
	} {
		if got := initialClank(in); got != want {
			t.Errorf("initialClank(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMinClank(t *testing.T) {
	for in, want := range map[string]string{
		"0.3.0": "0.3.0", "v0.3.0": "0.3.0", ">= 0.3.0": "0.3.0", ">= v0.2.1": "0.2.1",
		"0.3": "0.3.0", "1": "1.0.0", "^0.3.1": "0.3.1",
		// Upper bounds never count.
		">= 0.2.0, < 0.3.0": "0.2.0", "< 0.4.0, >= 0.2.0": "0.2.0", "< 0.4.0": "", "<= 0.4.0": "",
		"*": "", "": "", "banana": "",
	} {
		got := ""
		if v := minClank(in); v != nil {
			got = v.String()
		}
		if got != want {
			t.Errorf("minClank(%q) = %q, want %q", in, got, want)
		}
	}
}
