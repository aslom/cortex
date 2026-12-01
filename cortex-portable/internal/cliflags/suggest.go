// Package cliflags turns an unknown flag into a useful message.
//
// It exists because of what a mistyped flag used to produce: one line naming the
// unknown flag, then twenty-five lines of usage. The line that mattered scrolled off
// the top, and `--verssion` looked like `--version` failing rather than like a typo.
//
// Pure string work: no files, no network, nothing to audit. It is a package rather than
// a copy in each main so the two binaries cannot drift in how they answer the same
// mistake.
package cliflags

import (
	"fmt"
	"sort"
	"strings"
)

// Suggest returns a one-line message for an unknown flag, naming the closest known one
// when there is a plausible candidate.
//
// "Plausible" is bounded by edit distance rather than by returning the nearest match
// whatever it is: suggesting `--yes` for `--frobnicate` is worse than suggesting
// nothing, because it sends the reader after the wrong thing. The bound is a third of
// the typed flag's length, so a long flag tolerates more slips than a short one, which
// is how typos actually scale.
func Suggest(unknown string, known []string) string {
	best, bestDist := "", -1
	limit := len(unknown) / 3
	if limit < 1 {
		limit = 1
	}
	for _, k := range known {
		d := distance(strings.TrimLeft(unknown, "-"), strings.TrimLeft(k, "-"))
		if d <= limit && (bestDist < 0 || d < bestDist) {
			best, bestDist = k, d
		}
	}
	if best == "" {
		return fmt.Sprintf("unknown flag %s", unknown)
	}
	return fmt.Sprintf("unknown flag %s -- did you mean %s?", unknown, best)
}

// Known lists flags in a stable order, for the "known flags are:" line a caller prints
// when there is no close match.
func Known(flags []string) string {
	out := append([]string(nil), flags...)
	sort.Strings(out)
	return strings.Join(out, " ")
}

// distance is Levenshtein edit distance, two rows rather than a full matrix.
//
// Hand-rolled rather than a dependency: it is fifteen lines, and this program's one
// real dependency is cortex itself. Transpositions count as two edits here (not one, as
// Damerau–Levenshtein would), which is why the limit above is a third of the length
// rather than something tighter — "verssion" is one insertion, but "vresion" would be
// two under this metric.
func distance(a, b string) int {
	ar, br := []rune(a), []rune(b)
	prev := make([]int, len(br)+1)
	cur := make([]int, len(br)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		cur[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			cur[j] = min3(cur[j-1]+1, prev[j]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(br)]
}

func min3(a, b, c int) int {
	if b < a {
		a = b
	}
	if c < a {
		a = c
	}
	return a
}
