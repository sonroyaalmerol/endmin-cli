package prosecheck

import (
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// The rules of technical writing a fixed pattern can find, each as the skill
// states it.
const (
	saysPeriods   = "Use periods, not semicolons or em dashes."
	saysSlashes   = `No slashes, and no "(s)".`
	saysBuzzwords = `No buzzwords, no figurative language, no "please", and never "simply", "easy", or "quickly" in a procedure.`
	saysPointers  = `Never use "this" or "which" to point at a whole clause.`
	saysAnnounce  = "Don't pre-announce, and don't start consecutive sentences with the same phrase."
	saysReader    = `Talk to the reader as "you", in the present tense.`
	saysHeadings  = "Headings carry the point, in sentence case. One h1 per page, no skipped levels."
)

var technical = []pattern{
	{says: saysPeriods, re: base.LazyRegexp(`[A-Za-z)"']\s*;\s+\w`), skip: func(p paragraph) bool { return p.table }},
	{says: saysSlashes, re: base.LazyRegexp(`(?i)\b[a-z]{2,}/[a-z]{2,}\b|\w\(s\)`)},
	{says: saysBuzzwords, re: base.LazyRegexp(words(`please|simply|easy|easily|quickly`))},
	{says: saysPointers, re: base.LazyRegexp(`(?:^|[.!?]\s+)This\s+(?:is|was|means|makes|lets|allows|causes|happens|keeps|ensures|gives)\b|,\s+which\s+(?:means|is why|makes|lets|allows|causes)\b`)},
	{says: saysAnnounce, re: base.LazyRegexp(`(?i)\bin this (?:section|guide|document|page|tutorial|article),? (?:we|you)(?: will|'ll)\b|\bthis (?:section|guide|document|page|tutorial|article) (?:describes|explains|covers|shows|walks)\b|\blet's\b`), document: true},
	{says: saysReader, re: base.LazyRegexp(`(?i)\b(?:we|our|us|will)\b`), document: true, skip: inHeading},
}

// openers finds consecutive sentences that start with the same two words.
func (p paragraph) openers() []hit {
	var out []hit
	prev, from := "", 0
	ends := append(sentenceEnd().FindAllStringIndex(p.text, -1), []int{len(p.text), len(p.text)})
	for _, end := range ends {
		if end[0] < from {
			continue
		}
		fields := strings.Fields(strings.ToLower(p.text[from:end[0]]))
		opener := ""
		if len(fields) >= 2 {
			opener = fields[0] + " " + fields[1]
		}
		if opener != "" && opener == prev {
			out = append(out, hit{from: from, to: end[0], says: saysAnnounce, match: firstWords(p.raw[from:end[0]])})
		}
		prev, from = opener, end[1]
	}
	return out
}

// headingLevels finds, for each paragraph, a heading that skips a level or
// is a second h1.
func headingLevels(all []paragraph) [][]hit {
	out := make([][]hit, len(all))
	level, firsts := 0, 0
	for n, p := range all {
		if !p.heading {
			continue
		}
		mark := strings.TrimSpace(headingRe().FindString(p.source[0]))
		depth := len(mark)
		if depth == 1 {
			firsts++
		}
		if depth > level+1 && level > 0 || depth == 1 && firsts > 1 {
			out[n] = append(out[n], hit{from: 0, to: len(p.text), says: saysHeadings, match: strings.TrimSpace(p.source[0])})
		}
		level = depth
	}
	return out
}
