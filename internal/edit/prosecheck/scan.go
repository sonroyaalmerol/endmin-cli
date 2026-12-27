package prosecheck

import (
	"regexp"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// paragraph is a run of prose lines read together: sentences may cross its
// lines but not its ends. A heading, a list item and a table row each start
// one.
type paragraph struct {
	start int
	// lines are masked, source as written.
	lines, source []string
	// text is the lines with code, links and markup masked, joined by
	// newlines; masking keeps lengths, so an offset in it is one in raw.
	text, raw string
	heading   bool
	table     bool
}

func (p paragraph) lineOf(offset int) int {
	return p.start + strings.Count(p.text[:min(offset, len(p.text))], "\n")
}

var (
	fence     = base.LazyRegexp("^\\s*(```|~~~)")
	itemStart = base.LazyRegexp(`^\s*([-*+]|\d+[.)])\s+`)
	headingRe = base.LazyRegexp(`^\s{0,3}#{1,6}\s+`)
	ruler     = base.LazyRegexp(`^\s*([-*_=]\s*){3,}$`)
)

// paragraphs splits a document into the paragraphs of its prose, leaving out
// code blocks, front matter, comments and rulers.
func paragraphs(text string) []paragraph {
	lines := strings.Split(text, "\n")
	var out []paragraph
	var cur *paragraph
	end := func() {
		if cur != nil {
			cur.text = strings.Join(cur.lines, "\n")
			cur.raw = strings.Join(cur.source, "\n")
			out = append(out, *cur)
			cur = nil
		}
	}
	inFence, inComment, inFront := "", false, len(lines) > 0 && strings.TrimSpace(lines[0]) == "---"
	for i, raw := range lines {
		if inFront {
			inFront = i == 0 || strings.TrimSpace(raw) != "---"
			continue
		}
		if m := fence().FindStringSubmatch(raw); m != nil {
			end()
			switch {
			case inFence == "":
				inFence = m[1]
			case inFence == m[1]:
				inFence = ""
			}
			continue
		}
		if inFence != "" {
			continue
		}
		trimmed := strings.TrimSpace(raw)
		if inComment || strings.HasPrefix(trimmed, "<!--") {
			end()
			inComment = !strings.Contains(trimmed, "-->")
			continue
		}
		if trimmed == "" || ruler().MatchString(raw) {
			end()
			continue
		}
		heading, table := headingRe().MatchString(raw), strings.HasPrefix(trimmed, "|")
		if heading || table || itemStart().MatchString(raw) || cur != nil && (cur.heading || cur.table) {
			end()
		}
		if cur == nil {
			cur = &paragraph{start: i, heading: heading, table: table}
		}
		cur.lines = append(cur.lines, mask(raw))
		cur.source = append(cur.source, raw)
	}
	end()
	return out
}

var (
	codeSpan = base.LazyRegexp("`+[^`]*`+")
	linkTo   = base.LazyRegexp(`\]\([^)\s]*\)`)
	bareURL  = base.LazyRegexp(`\b[a-z][a-z0-9+.-]*://\S+`)
	htmlTag  = base.LazyRegexp(`</?[a-zA-Z][^>]*>`)
	linkRef  = base.LazyRegexp(`\]\[[^\]]*\]`)
)

// mask hides what in a line is not prose behind one word of its length.
func mask(line string) string {
	for _, re := range []*regexp.Regexp{codeSpan(), linkTo(), linkRef(), bareURL(), htmlTag()} {
		line = re.ReplaceAllStringFunc(line, blank)
	}
	return line
}

// blank is a stand-in for code: a word, since a span of code reads as one
// in a sentence.
func blank(s string) string {
	if len(s) < 2 {
		return strings.Repeat("x", len(s))
	}
	return "x" + strings.Repeat("_", len(s)-1)
}
