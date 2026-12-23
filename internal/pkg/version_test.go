package pkg

import "testing"

func TestSatisfiesOrDev(t *testing.T) {
	tests := []struct {
		version    string
		constraint string
		want       bool
	}{
		{"dev", ">= 99.99.99", true}, // dev satisfies anything
		{"dev", "*", true},
		{"dev", "", true},
		{"0.5.0", "", true}, // empty constraint satisfies anything
		{"0.5.0", ">= 0.4.0", true},
		{"0.3.0", ">= 0.5.0", false},
		{"0.5.0", "0.5.0", true},
		{"0.4.0", "0.5.0", false},
	}
	for _, tt := range tests {
		got := SatisfiesOrDev(tt.version, tt.constraint)
		if got != tt.want {
			t.Errorf("SatisfiesOrDev(%q, %q) = %v, want %v",
				tt.version, tt.constraint, got, tt.want)
		}
	}
}

func TestInitialClankConstraint(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"0.5.0", ">= 0.5.0"},
		{"1.2.3", ">= 1.2.3"},
		{"dev", ""},
		{"", ""},
		{"not-a-version", ""},
	}
	for _, tt := range tests {
		if got := initialClankConstraint(tt.in); got != tt.want {
			t.Errorf("initialClankConstraint(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestVersionSatisfies(t *testing.T) {
	tests := []struct {
		version    string
		constraint string
		want       bool
	}{
		// Wildcard
		{"1.0.0", "*", true},
		{"0.0.1", "*", true},

		// Exact version
		{"1.2.3", "1.2.3", true},
		{"1.2.4", "1.2.3", false},

		// Compatible range: "1.2" means >= 1.2.0, < 2.0.0
		{"1.2.0", "1.2", true},
		{"1.3.0", "1.2", true},
		{"1.1.9", "1.2", false},
		{"2.0.0", "1.2", false},

		// Major only: "1" means >= 1.0.0, < 2.0.0
		{"1.0.0", "1", true},
		{"1.9.9", "1", true},
		{"2.0.0", "1", false},
		{"0.9.0", "1", false},

		// >= constraint
		{"1.2.0", ">= 1.2.0", true},
		{"1.3.0", ">= 1.2.0", true},
		{"1.1.9", ">= 1.2.0", false},

		// < constraint
		{"1.9.9", "< 2.0.0", true},
		{"2.0.0", "< 2.0.0", false},

		// Compound: ">= 1.2.0, < 2.0.0"
		{"1.2.0", ">= 1.2.0, < 2.0.0", true},
		{"1.9.9", ">= 1.2.0, < 2.0.0", true},
		{"2.0.0", ">= 1.2.0, < 2.0.0", false},
		{"1.1.9", ">= 1.2.0, < 2.0.0", false},

		// Invalid
		{"notaversion", "1.0", false},
	}

	for _, tt := range tests {
		got := VersionSatisfies(tt.version, tt.constraint)
		if got != tt.want {
			t.Errorf("VersionSatisfies(%q, %q) = %v, want %v", tt.version, tt.constraint, got, tt.want)
		}
	}
}
