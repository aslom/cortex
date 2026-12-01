package cliflags

import (
	"strings"
	"testing"
)

func TestSuggest(t *testing.T) {
	known := []string{"--target", "--check", "--ref", "--restart", "--force",
		"--min-age", "--keep-backup", "--yes", "--version", "--help"}

	// The typo that prompted this: one insertion away.
	if got := Suggest("--verssion", known); !strings.Contains(got, "did you mean --version?") {
		t.Errorf("Suggest(--verssion) = %q, want a --version suggestion", got)
	}
	for _, c := range []struct{ in, want string }{
		{"--vesion", "--version"},
		{"--chek", "--check"},
		{"--restrt", "--restart"},
		{"--targt", "--target"},
		{"--yess", "--yes"},
	} {
		if got := Suggest(c.in, known); !strings.Contains(got, c.want) {
			t.Errorf("Suggest(%q) = %q, want it to name %q", c.in, got, c.want)
		}
	}

	// And NOT a guess when nothing is close: pointing somebody at the wrong flag is
	// worse than saying only that this one is unknown.
	for _, in := range []string{"--frobnicate", "--kubernetes", "--out", "--gzip"} {
		got := Suggest(in, known)
		if strings.Contains(got, "did you mean") {
			t.Errorf("Suggest(%q) = %q, which guesses; nothing there is close enough", in, got)
		}
		if !strings.Contains(got, in) {
			t.Errorf("Suggest(%q) = %q, which does not even name the flag", in, got)
		}
	}
}

func TestDistance(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"version", "verssion", 1},
		{"version", "version", 0},
		{"check", "chek", 1},
		{"yes", "force", 5},
		{"", "abc", 3},
	} {
		if got := distance(c.a, c.b); got != c.want {
			t.Errorf("distance(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}
