package prosecheck

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// fix is a change that needs no judgement: the words it replaces say nothing
// the replacement does not.
type fix struct {
	re   *regexp.Regexp
	with string
}

var fixes = []fix{
	{regexp.MustCompile(`[\x{2018}\x{2019}]`), "'"},
	{regexp.MustCompile(`[\x{201C}\x{201D}]`), `"`},
	{regexp.MustCompile(`(?i)\bin order to\b`), "to"},
	{regexp.MustCompile(`(?i)\bdue to the fact that\b`), "because"},
	{regexp.MustCompile(`(?i)\bat this point in time\b`), "now"},
	{regexp.MustCompile(`(?i)\b(?:it is|it's) (?:important|worth) (?:to note|noting) that\s+|\bit should be noted that\s+|\bneedless to say,?\s+`), ""},
	{regexp.MustCompile(`(?i)\butili[sz]e\b`), "use"},
	{regexp.MustCompile(`(?i)\butili[sz]es\b`), "uses"},
	{regexp.MustCompile(`(?i)\butili[sz]ed\b`), "used"},
	{regexp.MustCompile(`(?i)\butili[sz]ing\b`), "using"},
	{regexp.MustCompile(`(?i)\bmake use of\b`), "use"},
	{regexp.MustCompile(`(?i)\bmakes use of\b`), "uses"},
	{regexp.MustCompile(`(?i)\bmade use of\b`), "used"},
}

// FixText makes the fixes that need no judgement in prose outside code.
func FixText(text string) string {
	lines := strings.Split(normalize(text), "\n")
	inFence := ""
	for i, line := range lines {
		if m := fence.FindStringSubmatch(line); m != nil {
			switch {
			case inFence == "":
				inFence = m[1]
			case inFence == m[1]:
				inFence = ""
			}
			continue
		}
		if inFence == "" {
			lines[i] = fixLine(line)
		}
	}
	return strings.Join(lines, "\n")
}

// Fix makes the fixes that need no judgement in the lines a change adds to a
// document, and leaves the rest of it as it was.
func Fix(path, before, after string) string {
	if !Prose(path) || len(after) > maxSize {
		return after
	}
	before, after = normalize(before), normalize(after)
	marks := added(before, after)
	fixed := strings.Split(FixText(after), "\n")
	lines := strings.Split(after, "\n")
	if len(fixed) != len(lines) {
		return after
	}
	for i := range lines {
		if marks[i] {
			lines[i] = fixed[i]
		}
	}
	return strings.Join(lines, "\n")
}

// fixLine fixes a line between its code spans and link targets.
func fixLine(line string) string {
	var out base.TextBuffer
	last := 0
	for _, at := range untouchable(line) {
		out.Add(fixProse(line[last:at[0]]), line[at[0]:at[1]])
		last = at[1]
	}
	out.Add(fixProse(line[last:]))
	return out.String()
}

// untouchable are the parts of a line no fix may touch, in order.
func untouchable(line string) [][]int {
	var spans [][]int
	for _, re := range []*regexp.Regexp{codeSpan, linkTo, bareURL, htmlTag} {
		for _, at := range re.FindAllStringIndex(line, -1) {
			if !overlaps(spans, at) {
				spans = append(spans, at)
			}
		}
	}
	slices.SortFunc(spans, func(a, b []int) int { return a[0] - b[0] })
	return spans
}

func overlaps(spans [][]int, at []int) bool {
	for _, s := range spans {
		if at[0] < s[1] && s[0] < at[1] {
			return true
		}
	}
	return false
}

var sentenceStart = regexp.MustCompile(`(?:^|[.!?]\s+|^\s*(?:[-*+]|\d+[.)]|#+)\s+)$`)

func fixProse(text string) string {
	for _, f := range fixes {
		text = replaceKeepingCase(text, f)
	}
	return text
}

// replaceKeepingCase replaces as f says, starts the replacement with a
// capital where the words it replaces did, and capitalizes the word after a
// deletion at the start of a sentence.
func replaceKeepingCase(text string, f fix) string {
	var out base.TextBuffer
	last := 0
	for _, at := range f.re.FindAllStringIndex(text, -1) {
		with := f.with
		if first, _ := utf8.DecodeRuneInString(text[at[0]:]); unicode.IsUpper(first) {
			with = capitalize(with)
		}
		out.Add(text[last:at[0]], with)
		last = at[1]
		if with == "" && sentenceStart.MatchString(out.String()) && last < len(text) {
			r, size := utf8.DecodeRuneInString(text[last:])
			out.Add(string(unicode.ToUpper(r)))
			last += size
		}
	}
	out.Add(text[last:])
	return out.String()
}

func capitalize(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}
