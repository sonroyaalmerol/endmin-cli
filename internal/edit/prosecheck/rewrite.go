package prosecheck

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Passage is a run of added lines of a document that may break rules: what a
// reviewer rewrites, and nothing around it.
type Passage struct {
	// From and To are the lines of the document it spans, from zero, To
	// past the end.
	From, To int
	Text     string
	Found    []Finding
}

// Notes say what the check found in the passage, by line of the passage.
func (p Passage) Notes() string {
	var b base.TextBuffer
	for _, f := range p.Found {
		b.Addf("- line %d, %s %q: %s\n", f.Line-p.From, f.Name(), f.Match, f.Says)
	}
	return strings.TrimRight(b.String(), "\n")
}

// Passages are the parts of after a reviewer rewrites: each paragraph the
// change adds to, cut to its added lines, that has a finding.
func Passages(path, before, after string) []Passage {
	found := Check(path, before, after)
	if len(found) == 0 {
		return nil
	}
	before, after = normalize(before), normalize(after)
	marks := added(before, after)
	lines := strings.Split(after, "\n")
	var out []Passage
	for _, p := range paragraphs(after) {
		from, to := p.start, p.start+len(p.lines)
		for from < to && !marks[from] {
			from++
		}
		for to > from && !marks[to-1] {
			to--
		}
		var in []Finding
		for _, f := range found {
			if f.Line-1 >= from && f.Line-1 < to {
				in = append(in, f)
			}
		}
		if len(in) > 0 && !slices.Contains(marks[from:to], false) {
			out = append(out, Passage{From: from, To: to, Text: strings.Join(lines[from:to], "\n"), Found: in})
		}
	}
	return out
}

// Apply puts rewritten passages in place of theirs; texts holds the new text
// of each passage, in the order Passages gave them.
func Apply(after string, passages []Passage, texts []string) string {
	lines := strings.Split(normalize(after), "\n")
	for i := len(passages) - 1; i >= 0; i-- {
		p := passages[i]
		lines = slices.Replace(lines, p.From, p.To, strings.Split(texts[i], "\n")...)
	}
	return strings.Join(lines, "\n")
}

var (
	digits    = base.LazyRegexp(`\d+(?:[.,]\d+)*`)
	structure = base.LazyRegexp(`^\s*(?:#{1,6}\s|[-*+]\s|\d+[.)]\s|>|\|)`)
)

// Kept says why a rewrite of old cannot replace it, or nil when it can: it
// keeps every code span, link, address and number, the marks that start its
// headings, items and quotes, and breaks fewer rules than old without
// breaking a new one.
func Kept(old, rewritten string) error { return kept(old, rewritten, document) }

// KeptMessage is Kept for a commit message.
func KeptMessage(old, rewritten string) error { return kept(old, rewritten, message) }

func kept(old, rewritten string, k kind) error {
	old, rewritten = normalize(old), normalize(strings.Trim(rewritten, "\n"))
	if strings.TrimSpace(rewritten) == "" {
		return errors.New("the rewrite is empty")
	}
	for _, re := range []*regexp.Regexp{codeSpan(), linkTo(), bareURL(), digits()} {
		if missing := lost(re.FindAllString(old, -1), re.FindAllString(rewritten, -1)); missing != "" {
			return fmt.Errorf("the rewrite drops or changes %q, which stays exactly as written", missing)
		}
		if extra := lost(re.FindAllString(rewritten, -1), re.FindAllString(old, -1)); extra != "" {
			return fmt.Errorf("the rewrite adds %q, which the passage does not have", extra)
		}
	}
	if a, b := marks(old), marks(rewritten); !slices.Equal(a, b) {
		return fmt.Errorf("the rewrite changes how lines start (%q became %q); keep every heading, list item and quote", strings.Join(a, " "), strings.Join(b, " "))
	}
	before, after := checkAll(old, k), checkAll(rewritten, k)
	broken := map[string]bool{}
	for _, f := range before {
		broken[f.Says] = true
	}
	for _, f := range after {
		if !broken[f.Says] {
			return fmt.Errorf("the rewrite breaks %s with %q, which the passage did not: %s", f.Name(), f.Match, f.Says)
		}
	}
	if len(after) >= len(before) {
		return errUnchanged
	}
	return nil
}

// errUnchanged is a rewrite that fixes nothing, as when every finding was
// wrong for the text: it is no error of the model, and the passage stays.
var errUnchanged = errors.New("the rewrite fixes none of the findings")

// Unchanged says whether a rewrite was refused only for fixing nothing.
func Unchanged(err error) bool { return errors.Is(err, errUnchanged) }

// lost is the first of want that got does not hold as often.
func lost(want, got []string) string {
	count := map[string]int{}
	for _, s := range got {
		count[s]++
	}
	for _, s := range want {
		if count[s] == 0 {
			return s
		}
		count[s]--
	}
	return ""
}

func marks(text string) []string {
	var out []string
	for line := range strings.SplitSeq(text, "\n") {
		if m := structure().FindString(line); m != "" {
			out = append(out, strings.TrimSpace(m))
		}
	}
	return out
}
