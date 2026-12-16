package merge

import (
	"errors"
	"slices"
	"strings"
	"unicode"
)

var (
	// ErrNotSeen says the edit does not fit the older version either.
	ErrNotSeen = errors.New("merge: the text is not in the older version")
	// ErrClash says the edit and what happened since change the same words.
	ErrClash = errors.New("merge: both changed the same words")
)

// Carried is an edit moved to the current version of a file.
type Carried struct {
	Text string // the whole file with the edit
	// Line and Lines are where the edit is in the current file, from 1, also
	// when it clashes.
	Line, Lines int
}

// Carry replaces old with new as if it were done on seen, an older version of
// now, and brings the change over to now. Each side keeps what it changed; it
// fails when they changed the same words, or when it is not plain where the
// change belongs.
func Carry(seen, now, old, new string) (Carried, error) {
	at := strings.Index(seen, old)
	if at < 0 || strings.Contains(seen[at+1:], old) {
		// Nowhere, or in more than one place.
		return Carried{}, ErrNotSeen
	}
	merged, clash, ok := three(seen, now, seen[:at]+new+seen[at+len(old):])
	if !ok {
		return Carried{Line: clash.To + 1, Lines: clash.ToEnd - clash.To}, ErrClash
	}
	return Carried{Text: merged}, nil
}

// Three merges what ours and theirs changed of base; false when they changed
// the same words.
func Three(base, ours, theirs string) (string, bool) {
	merged, _, ok := three(base, ours, theirs)
	return merged, ok
}

// three merges by lines. Lines that both changed are merged word by word, if
// no more than one side has more or fewer of them: else the order of what each
// put in would be a guess. It returns where in ours a clash is.
func three(base, ours, theirs string) (merged string, clash Hunk, ok bool) {
	b, o, t := strings.SplitAfter(base, "\n"), strings.SplitAfter(ours, "\n"), strings.SplitAfter(theirs, "\n")
	mine, other := Diff(b, o), Diff(b, t)
	var out []string
	write := func(lines []string) { out = append(out, lines...) }
	at := 0
	for len(mine) > 0 || len(other) > 0 {
		switch {
		case len(other) == 0 || len(mine) > 0 && before(mine[0], other[0]):
			h := mine[0]
			write(b[at:h.From])
			write(o[h.To:h.ToEnd])
			at, mine = h.FromEnd, mine[1:]
		case len(mine) == 0 || before(other[0], mine[0]):
			h := other[0]
			write(b[at:h.From])
			write(t[h.To:h.ToEnd])
			at, other = h.FromEnd, other[1:]
		default:
			// All that hangs together with the first of each.
			m, h := mine[0], other[0]
			mine, other = mine[1:], other[1:]
			for {
				grown := false
				if len(mine) > 0 && !before(Hunk{From: min(m.From, h.From), FromEnd: max(m.FromEnd, h.FromEnd)}, mine[0]) {
					m.FromEnd, m.ToEnd, mine, grown = mine[0].FromEnd, mine[0].ToEnd, mine[1:], true
				}
				if len(other) > 0 && !before(Hunk{From: min(m.From, h.From), FromEnd: max(m.FromEnd, h.FromEnd)}, other[0]) {
					h.FromEnd, h.ToEnd, other, grown = other[0].FromEnd, other[0].ToEnd, other[1:], true
				}
				if !grown {
					break
				}
			}
			from, end := min(m.From, h.From), max(m.FromEnd, h.FromEnd)
			// Both sides of the same lines of base.
			m = Hunk{from, end, m.To - (m.From - from), m.ToEnd + (end - m.FromEnd)}
			h = Hunk{from, end, h.To - (h.From - from), h.ToEnd + (end - h.FromEnd)}
			mineText, otherText := strings.Join(o[m.To:m.ToEnd], ""), strings.Join(t[h.To:h.ToEnd], "")
			sameLines := m.ToEnd-m.To == end-from || h.ToEnd-h.To == end-from
			text, merges := mineText, mineText == otherText
			if !merges && sameLines && end > from {
				text, merges = words(strings.Join(b[from:end], ""), mineText, otherText)
			}
			if !merges {
				return "", m, false
			}
			write(b[at:from])
			out = append(out, text)
			at = end
		}
	}
	write(b[at:])
	return strings.Join(out, ""), Hunk{}, true
}

// words merges what ours and theirs changed of base, word by word.
func words(base, ours, theirs string) (string, bool) {
	b, o, t := split(base), split(ours), split(theirs)
	mine, other := Diff(b, o), Diff(b, t)
	var out []string
	at := 0
	for len(mine) > 0 || len(other) > 0 {
		var h Hunk
		var side []string
		switch {
		case len(other) == 0 || len(mine) > 0 && before(mine[0], other[0]):
			h, side, mine = mine[0], o, mine[1:]
		case len(mine) == 0 || before(other[0], mine[0]):
			h, side, other = other[0], t, other[1:]
		default:
			m := mine[0]
			h, side = other[0], t
			if m.From != h.From || m.FromEnd != h.FromEnd || !slices.Equal(o[m.To:m.ToEnd], t[h.To:h.ToEnd]) {
				return "", false
			}
			mine, other = mine[1:], other[1:]
		}
		out = append(append(out, b[at:h.From]...), side[h.To:h.ToEnd]...)
		at = h.FromEnd
	}
	return strings.Join(append(out, b[at:]...), ""), true
}

// before says whether a ends before b starts. Two that put something in at
// the same place are in no order.
func before(a, b Hunk) bool {
	return a.FromEnd <= b.From && (a.From != a.FromEnd || b.From > a.From)
}

// split cuts text into words, runs of spaces, line ends and single marks.
func split(text string) []string {
	var out []string
	class := func(r rune) int {
		switch {
		case r == '\n':
			return 0
		case unicode.IsSpace(r):
			return 1
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
			return 2
		}
		return 3
	}
	start, last := 0, -1
	for i, r := range text {
		c := class(r)
		if i > start && (c != last || c == 0 || c == 3) {
			out = append(out, text[start:i])
			start = i
		}
		last = c
	}
	if start < len(text) {
		out = append(out, text[start:])
	}
	return out
}
