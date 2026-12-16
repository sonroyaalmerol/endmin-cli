package rfc

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
)

// paragraph is a run of lines between blank lines, of one section.
type paragraph struct {
	first, end int // lines
	// figure says whether it is drawn or quoted rather than written: it is
	// indented past the text around it.
	figure bool
}

// paragraphs are those of lines [first, end).
func (d *Document) paragraphs(first, end int) []paragraph {
	margin := d.margin(first, end)
	var out []paragraph
	for i := first; i < end; {
		if len(d.line(i)) == 0 {
			i++
			continue
		}
		start := i
		deep := true
		for i < end && len(d.line(i)) > 0 {
			if indent(d.line(i)) <= margin {
				deep = false
			}
			i++
		}
		out = append(out, paragraph{first: start, end: i, figure: deep})
	}
	return out
}

// margin is the indent most lines of [first, end) have: that of its text.
func (d *Document) margin(first, end int) int {
	counts := map[int]int{}
	for i := first; i < end; i++ {
		if text := d.line(i); len(text) > 0 {
			counts[indent(text)]++
		}
	}
	best, most := 0, 0
	for at, n := range counts {
		if n > most || n == most && at < best {
			best, most = at, n
		}
	}
	return best
}

// joined is a paragraph as one line, its words split at the end of a line
// put back together.
func (d *Document) joined(p paragraph) string {
	size := 0
	for i := p.first; i < p.end; i++ {
		size += d.lines[i].end - d.lines[i].start + 1
	}
	out := make([]byte, 0, size)
	for i := p.first; i < p.end; i++ {
		text := bytes.TrimSpace(d.line(i))
		if n := len(out); n > 0 {
			// A word broken at a hyphen to fit the line joins up again; a
			// hyphenated name such as "Content-Type" stays as it is.
			broken := out[n-1] == '-' && n > 1 && out[n-2] >= 'a' && out[n-2] <= 'z' && len(text) > 0 && text[0] >= 'a' && text[0] <= 'z'
			if !broken {
				out = append(out, ' ')
			}
		}
		// Runs of spaces, which the text uses to align, become one.
		for j, c := range text {
			if (c == ' ' || c == '\t') && j > 0 && (text[j-1] == ' ' || text[j-1] == '\t') {
				continue
			}
			if c == '\t' {
				c = ' '
			}
			out = append(out, c)
		}
	}
	return string(out)
}

// para is a paragraph of the whole text, joined, kept for searching.
type para struct {
	paragraph
	text, lower string
	section     *Section
}

// allParas are the paragraphs of the text with something to search: not the
// table of contents, and not a heading alone.
func (d *Document) allParas() []para {
	d.parasOnce.Do(func() {
		for _, p := range d.paragraphs(0, len(d.lines)) {
			s := d.Containing(p.first)
			if d.inContents(p.first) || p.end-p.first == 1 && s.heading == p.first {
				continue
			}
			text := d.joined(p)
			d.paras = append(d.paras, para{paragraph: p, text: text, lower: strings.ToLower(text), section: s})
		}
	})
	return d.paras
}

// Match is a place in an RFC where some text is.
type Match struct {
	Section *Section
	Text    string // the paragraph, cut around the text when it is long
}

// matchContext is how much of a long paragraph is shown on either side of
// what was found.
const matchContext = 240

// Search finds the paragraphs that have every word of query in them,
// ignoring case, in the order of the text.
func (d *Document) Search(query string, limit int) (matches []Match, total int) {
	terms := strings.Fields(strings.ToLower(query))
	if len(terms) == 0 {
		return nil, 0
	}
	for _, p := range d.allParas() {
		text, lower := p.text, p.lower
		at := -1
		for _, term := range terms {
			i := strings.Index(lower, term)
			if i < 0 {
				at = -1
				break
			}
			if at < 0 || i < at {
				at = i
			}
		}
		if at < 0 {
			continue
		}
		total++
		if limit > 0 && len(matches) >= limit {
			continue
		}
		matches = append(matches, Match{Section: p.section, Text: around(text, at)})
	}
	return matches, total
}

// around cuts text to the part around index at, at word boundaries.
func around(text string, at int) string {
	if len(text) <= 2*matchContext {
		return text
	}
	start, end := max(at-matchContext, 0), min(at+matchContext, len(text))
	if start > 0 {
		if i := strings.IndexByte(text[start:], ' '); i >= 0 && start+i < at {
			start += i + 1
		}
	}
	if end < len(text) {
		if i := strings.LastIndexByte(text[:end], ' '); i > at {
			end = i
		}
	}
	out := text[start:end]
	if start > 0 {
		out = "…" + out
	}
	if end < len(text) {
		out += "…"
	}
	return out
}

// inContents says whether line i is in the table of contents.
func (d *Document) inContents(i int) bool {
	return key(d.Containing(i).Title) == "table of contents" && d.Containing(i).Number == ""
}

// Requirement is a sentence that states what an implementation must, should
// or may do, in the words of BCP 14.
type Requirement struct {
	Section  *Section
	Keywords []string // as they appear, such as MUST NOT
	Text     string

	line int
}

var (
	bcp14 = regexp.MustCompile(`\b(?:MUST NOT|MUST|SHALL NOT|SHALL|SHOULD NOT|SHOULD|NOT RECOMMENDED|RECOMMENDED|REQUIRED|MAY|OPTIONAL)\b`)
	// sentenceEnd ends a sentence: a full stop and a space before what can
	// start one, unless the stop ends an abbreviation.
	sentenceEnd   = regexp.MustCompile(`[.!?]["')\]]?\s+["(\[]?[A-Z0-9]`)
	abbreviations = []string{"e.g.", "i.e.", "etc.", "cf.", "vs.", "Sec.", "Fig.", "No.", "al.", "Ed.", "Inc."}
	boilerplate   = regexp.MustCompile(`(?i)are to be interpreted as described in`)
)

// UsesBCP14 says whether the RFC says its capitals are those of BCP 14, so
// that a MUST in it is a requirement.
func (d *Document) UsesBCP14() bool {
	return bytes.Contains(d.text, []byte("BCP 14")) || bytes.Contains(d.text, []byte("RFC 2119")) || bytes.Contains(d.text, []byte("[RFC2119]"))
}

// Requirements are the sentences of section s, its subsections with it, that
// have a BCP 14 keyword in capitals; only those with one of keywords when it
// is not empty. With s nil, those of the whole RFC.
func (d *Document) Requirements(s *Section, keywords []string) []Requirement {
	d.reqsOnce.Do(func() {
		for _, p := range d.allParas() {
			if p.figure || !bcp14.MatchString(p.text) || boilerplate.MatchString(p.text) {
				continue
			}
			for _, sentence := range sentences(p.text) {
				if found := bcp14.FindAllString(sentence, -1); len(found) > 0 {
					d.reqs = append(d.reqs, Requirement{Section: p.section, Keywords: slices.Compact(found), Text: sentence, line: p.first})
				}
			}
		}
	})
	var out []Requirement
	for _, r := range d.reqs {
		if s != nil && s.Level > 0 && (r.line <= s.heading || r.line >= s.end) {
			continue
		}
		if len(keywords) > 0 && !slices.ContainsFunc(r.Keywords, func(k string) bool { return slices.Contains(keywords, k) }) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// sentences splits text into its sentences.
func sentences(text string) []string {
	var out []string
	start := 0
	for _, m := range sentenceEnd.FindAllStringIndex(text, -1) {
		stop := strings.IndexAny(text[m[0]:], ".!?") + m[0] + 1
		for stop < len(text) && strings.ContainsRune(`"')]`, rune(text[stop])) {
			stop++
		}
		if slices.ContainsFunc(abbreviations, func(a string) bool { return strings.HasSuffix(text[:stop], " "+a) || text[:stop] == a }) {
			continue
		}
		// A number such as "Section 3." does not end a sentence before the
		// next part of it.
		if stop >= 2 && text[stop-2] >= '0' && text[stop-2] <= '9' && strings.HasSuffix(strings.TrimRight(text[:stop-1], "0123456789."), "Section ") {
			continue
		}
		if sentence := strings.TrimSpace(text[start:stop]); sentence != "" {
			out = append(out, sentence)
		}
		start = stop
	}
	if rest := strings.TrimSpace(text[start:]); rest != "" {
		out = append(out, rest)
	}
	return out
}
