package edit

import (
	"strings"
	"unicode/utf8"

	"github.com/sergi/go-diff/diffmatchpatch"
)

// Hunk is a run of lines or words that changed: From..FromEnd became To..ToEnd.
type Hunk struct{ From, FromEnd, To, ToEnd int }

// Lines compares two files by lines.
func Lines(before, after string) []Hunk {
	a, b := strings.Split(before, "\n"), strings.Split(after, "\n")
	if before == "" {
		a = nil
	}
	return Diff(a, b)
}

// Diff compares two sequences.
func Diff(a, b []string) []Hunk {
	seen := make(map[string]rune, len(a))
	var hunks []Hunk
	from, to, open := 0, 0, false
	for _, part := range diffmatchpatch.New().DiffMainRunes(runes(seen, a), runes(seen, b), false) {
		count := utf8.RuneCountInString(part.Text)
		if part.Type == diffmatchpatch.DiffEqual {
			from, to, open = from+count, to+count, false
			continue
		}
		if !open {
			hunks, open = append(hunks, Hunk{from, from, to, to}), true
		}
		if part.Type == diffmatchpatch.DiffDelete {
			from += count
		} else {
			to += count
		}
		hunks[len(hunks)-1].FromEnd, hunks[len(hunks)-1].ToEnd = from, to
	}
	return hunks
}

const (
	firstSurrogate = 0xD800
	surrogates     = 0x800
)

// runes stands each distinct line for one rune. go-diff has this too, but its
// version takes surrogates, which do not survive its strings.
func runes(seen map[string]rune, lines []string) []rune {
	out := make([]rune, len(lines))
	for i, line := range lines {
		r, ok := seen[line]
		if !ok {
			if r = rune(len(seen) + 1); r >= firstSurrogate {
				r += surrogates
			}
			seen[line] = r
		}
		out[i] = r
	}
	return out
}
