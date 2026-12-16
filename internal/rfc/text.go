package rfc

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Document is the text of an RFC without its page breaks, with its sections.
type Document struct {
	Number int
	// Sections are in the order of the text. The first is the front matter
	// up to the first heading, with no number and no title.
	Sections []Section
	// FromContents says whether the sections were found from the table of
	// contents, rather than by the look of the headings alone.
	FromContents bool

	text  []byte
	lines []span // of text

	grammarOnce sync.Once
	grammar     []Rule
	parasOnce   sync.Once
	paras       []para
	reqsOnce    sync.Once
	reqs        []Requirement

	candidates []candidate // lines that may be headings, while parsing
}

// candidate is a line that may be a heading: short, after a blank line.
type candidate struct {
	line          int
	text          string
	number, title string
}

// span is a line of the text, without its end of line.
type span struct{ start, end int }

// Section is a part of an RFC under a heading.
type Section struct {
	Number string // such as "3.2" or "A.1"; empty for one without a number
	Title  string
	Level  int
	// heading is the line of the heading; own ends the section's own text,
	// where its first subsection starts; end ends its subsections too.
	heading, own, end int
}

func (d *Document) line(i int) []byte { return d.text[d.lines[i].start:d.lines[i].end] }

// Name is how the section is shown: its number and title.
func (s *Section) Name() string {
	switch {
	case s.Number == "":
		return s.Title
	case s.Title == "":
		return s.Number
	}
	return s.Number + " " + s.Title
}

// Lines is how many lines the section has, its subsections with it.
func (s *Section) Lines() int { return s.end - s.heading }

// Parse reads the text of RFC n.
func Parse(n int, raw []byte) *Document {
	d := &Document{Number: n}
	d.text, d.lines = unpaginate(raw)
	d.sections()
	return d
}

var (
	footer    = regexp.MustCompile(`(?i)\[page [0-9ivxlcdm]+\]\s*$`)
	month     = `(?:January|February|March|April|May|June|July|August|September|October|November|December)`
	pageTop   = regexp.MustCompile(`^\s*RFC[: ]\s*\d+|^\s*` + month + `\s+\d{4}\s*$|\s{2,}` + month + `\s+\d{4}\s*$`)
	endOfText = []byte(".:;!?")
)

// unpaginate takes out page feeds with the footer before them and the header
// after them, and joins a paragraph a page break split. The text it returns
// has its lines ended by \n, without spaces at their ends.
func unpaginate(raw []byte) ([]byte, []span) {
	raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	in := bytes.Split(raw, []byte("\n"))
	out := make([]byte, 0, len(raw))
	var lines []span
	add := func(b []byte) {
		start := len(out)
		out = append(out, bytes.TrimRight(b, " \t\r")...)
		lines = append(lines, span{start, len(out)})
		out = append(out, '\n')
	}
	blank := func(i int) bool { return len(bytes.TrimSpace(in[i])) == 0 }
	dropBlanks := func() {
		for len(lines) > 0 && lines[len(lines)-1].end == lines[len(lines)-1].start {
			out = out[:lines[len(lines)-1].start]
			lines = lines[:len(lines)-1]
		}
	}
	for i := 0; i < len(in); i++ {
		feed := bytes.IndexByte(in[i], '\f')
		if feed < 0 {
			add(in[i])
			continue
		}
		// The page ends: its blank lines and footer go.
		dropBlanks()
		if len(lines) > 0 && footer.Match(out[lines[len(lines)-1].start:lines[len(lines)-1].end]) {
			out = out[:lines[len(lines)-1].start]
			lines = lines[:len(lines)-1]
			dropBlanks()
		}
		// What follows the feed on its line starts the next page.
		in[i] = bytes.ReplaceAll(in[i][feed+1:], []byte("\f"), nil)
		next := i
		for next < len(in) && (blank(next) || bytes.Equal(bytes.TrimSpace(in[next]), []byte("\f"))) {
			next++
		}
		// The page's header is its first lines up to a blank one.
		top := next
		for top < len(in) && top-next < 4 && !blank(top) {
			top++
		}
		if slices.ContainsFunc(in[next:top], pageTop.Match) {
			next = top
			for next < len(in) && blank(next) {
				next++
			}
		}
		if next >= len(in) {
			break
		}
		if len(lines) > 0 && !continues(out[lines[len(lines)-1].start:lines[len(lines)-1].end], in[next]) {
			add(nil)
		}
		i = next - 1
	}
	dropBlanks()
	return out, lines
}

// continues says whether next carries on the paragraph that prev ends.
func continues(prev, next []byte) bool {
	if len(prev) == 0 || len(bytes.TrimSpace(next)) == 0 {
		return false
	}
	if bytes.IndexByte(endOfText, prev[len(prev)-1]) >= 0 {
		return false
	}
	return indent(prev) == indent(next) && indent(prev) > 0
}

func indent(b []byte) int {
	n := 0
	for n < len(b) && (b[n] == ' ' || b[n] == '\t') {
		n++
	}
	return n
}

// entry is a line of the table of contents.
type entry struct {
	number, title string
}

var (
	// leader is the dots and page number that end an entry of a paginated
	// table of contents, or only the page number, far to the right.
	leader       = regexp.MustCompile(`(?:\s*(?:\.\s?){2,}\s*[0-9ivxlc]*|\s{2,}[0-9ivxlc]+)\s*$`)
	numbered     = regexp.MustCompile(`^(\d+(?:\.\d+)*)\.?\s+(\S.*)$`)
	lettered     = regexp.MustCompile(`^([A-Z](?:\.\d+)+|[A-Z])\.\s*(\S.*)$`)
	appendix     = regexp.MustCompile(`(?i)^appendix\s+([A-Z](?:\.\d+)*)\.?:?\s*(\S.*)?$`)
	frontMatter  = []string{"abstract", "status of this memo", "copyright notice", "table of contents"}
	maxHeading   = 100
	contentsName = []byte("table of contents")
)

// split reads a heading or an entry of the contents as its number and title.
func split(text string) (string, string) {
	text = strings.TrimSpace(text)
	for _, pattern := range []*regexp.Regexp{appendix, numbered, lettered} {
		if m := pattern.FindStringSubmatch(text); m != nil {
			return strings.TrimSuffix(m[1], "."), oneLine(gap.Split(m[2], 2)[0])
		}
	}
	return "", oneLine(text)
}

// gap ends a heading that its paragraph's first words follow on its line.
var gap = regexp.MustCompile(`\s{3,}`)

func level(number string) int {
	if number == "" {
		return 1
	}
	return strings.Count(number, ".") + 1
}

// contents reads the table of contents: its entries, and the line after it.
func (d *Document) contents() ([]entry, int) {
	start := -1
	for i := range d.lines {
		if bytes.EqualFold(bytes.TrimSpace(d.line(i)), contentsName) {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return nil, 0
	}
	var entries []entry
	leaders := false
	i := start
	for ; i < len(d.lines); i++ {
		text := d.line(i)
		if len(bytes.TrimSpace(text)) == 0 {
			continue
		}
		withLeader := leader.Match(text)
		if len(entries) == 0 {
			leaders = withLeader
		}
		if leaders && !withLeader {
			// A long title wraps onto the next line, which has the leader.
			if j := d.nextText(i); j > 0 && indent(d.line(j)) > indent(text) && leader.Match(d.line(j)) {
				joined := strings.TrimSpace(string(text)) + " " + strings.TrimSpace(string(d.line(j)))
				entries = append(entries, toEntry(joined, true))
				i = j
				continue
			}
			break
		}
		if !leaders && indent(text) == 0 && len(entries) > 0 {
			break
		}
		if !leaders && len(entries) > 0 && indent(text) > indent(d.line(d.prevText(i)))+4 {
			// The rest of a title too long for its line.
			last := &entries[len(entries)-1]
			last.title += " " + strings.TrimSpace(string(text))
			continue
		}
		entries = append(entries, toEntry(string(text), leaders))
	}
	return entries, i
}

func toEntry(text string, leaders bool) entry {
	if leaders {
		text = leader.ReplaceAllString(text, "")
	}
	number, title := split(text)
	return entry{number: number, title: title}
}

func (d *Document) nextText(i int) int {
	for j := i + 1; j < len(d.lines); j++ {
		if len(bytes.TrimSpace(d.line(j))) > 0 {
			return j
		}
	}
	return -1
}

func (d *Document) prevText(i int) int {
	for j := i - 1; j >= 0; j-- {
		if len(bytes.TrimSpace(d.line(j))) > 0 {
			return j
		}
	}
	return 0
}

// key folds a title for comparing a heading to an entry of the contents.
func key(title string) string {
	return strings.ToLower(oneLine(title))
}

// starts says whether a heading's title is the entry's: the one may be cut
// short where its line ended. The titles are both one line already.
func starts(heading, entry string) bool {
	if heading == "" || entry == "" {
		return heading == entry
	}
	short := min(len(heading), len(entry), 24)
	return strings.EqualFold(heading[:short], entry[:short])
}

// headingAt reads line i as a heading, when it may be one: it follows a blank
// line and is short.
func (d *Document) headingAt(i int) (string, bool) {
	text := d.line(i)
	if len(text) == 0 || len(text) > maxHeading || (i > 0 && len(bytes.TrimSpace(d.line(i-1))) > 0) {
		return "", false
	}
	return strings.TrimSpace(string(text)), true
}

func (d *Document) sections() {
	d.readCandidates()
	defer func() { d.candidates = nil }()
	entries, after := d.contents()
	var found []Section
	if len(entries) > 0 {
		lines := make([]int, len(entries))
		at := after
		for k, e := range entries {
			lines[k] = d.match(e, at, len(d.lines), true)
			if lines[k] < 0 && len(found) == 0 {
				// The first heading may come before the contents.
				lines[k] = d.match(e, 0, after, true)
			}
			if lines[k] >= 0 {
				found = append(found, Section{})
				at = lines[k] + 1
			}
		}
		// A heading that words its title unlike the contents is found by its
		// number, between the headings around it.
		for k, e := range entries {
			if lines[k] >= 0 || e.number == "" {
				continue
			}
			from, to := after, len(d.lines)
			for j := k - 1; j >= 0; j-- {
				if lines[j] >= 0 {
					from = lines[j] + 1
					break
				}
			}
			for j := k + 1; j < len(entries); j++ {
				if lines[j] >= 0 {
					to = lines[j]
					break
				}
			}
			lines[k] = d.match(e, from, to, false)
		}
		found = found[:0]
		for k, e := range entries {
			if lines[k] < 0 {
				continue
			}
			title := e.title
			if text, ok := d.headingAt(lines[k]); ok {
				if _, body := split(text); !starts(body, e.title) {
					title = body
				}
			}
			found = append(found, Section{Number: e.number, Title: title, Level: level(e.number), heading: lines[k]})
		}
		slices.SortStableFunc(found, func(a, b Section) int { return a.heading - b.heading })
		d.FromContents = len(found)*2 >= len(entries)
	}
	if !d.FromContents {
		found = d.byLook()
	}
	// The front matter has headings of its own before the contents.
	var front []Section
	limit := len(d.lines)
	if len(found) > 0 {
		limit = found[0].heading
	}
	for i := 0; i < limit; i++ {
		text, ok := d.headingAt(i)
		if ok && indent(d.line(i)) == 0 && slices.Contains(frontMatter, key(text)) {
			front = append(front, Section{Title: text, Level: 1, heading: i})
		}
	}
	found = append(front, found...)
	d.Sections = append([]Section{{Level: 0, heading: -1}}, found...)
	for i := range d.Sections {
		s := &d.Sections[i]
		s.own, s.end = len(d.lines), len(d.lines)
		if i+1 < len(d.Sections) {
			s.own = d.Sections[i+1].heading
		}
		for j := i + 1; j < len(d.Sections); j++ {
			if d.Sections[j].Level <= s.Level || s.Level == 0 {
				s.end = d.Sections[j].heading
				break
			}
		}
	}
	d.Sections[0].heading = 0
}

// headingStart says whether a heading may start with c: a number, or a
// capital, as "Appendix A", "A.1" and "Security Considerations" do.
func headingStart(c byte) bool { return c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' }

// match is the line in [from, to) of the heading of e, or -1. Without
// byTitle, a heading of the same number at the margin will do.
func (d *Document) match(e entry, from, to int, byTitle bool) int {
	at, _ := slices.BinarySearchFunc(d.candidates, from, func(c candidate, line int) int { return c.line - line })
	for _, c := range d.candidates[at:] {
		if c.line >= to {
			break
		}
		if c.number != e.number {
			continue
		}
		switch {
		case !byTitle:
			if indent(d.line(c.line)) <= 2 {
				return c.line
			}
		case e.number == "":
			if k := key(c.text); k == key(e.title) || strings.TrimPrefix(k, "the ") == key(e.title) {
				return c.line
			}
		case starts(c.title, e.title):
			return c.line
		}
	}
	return -1
}

// readCandidates finds the lines that may be headings, once.
func (d *Document) readCandidates() {
	for i := range d.lines {
		line := d.line(i)
		if at := indent(line); at == len(line) || !headingStart(line[at]) {
			continue
		}
		if text, ok := d.headingAt(i); ok {
			number, title := split(text)
			d.candidates = append(d.candidates, candidate{line: i, text: text, number: number, title: title})
		}
	}
}

var lookOfHeading = regexp.MustCompile(`^(?:\d+(?:\.\d+)*\.?|[A-Z]\.(?:\d+\.?)*|(?i:appendix)\s+[A-Z](?:\.\d+)*\.?:?)\s+\S`)

// byLook finds headings in a text without contents: numbered lines at the
// left margin after a blank line, and short unnumbered ones between blanks.
func (d *Document) byLook() []Section {
	var found []Section
	for i := range d.lines {
		text, ok := d.headingAt(i)
		if !ok || indent(d.line(i)) > 0 {
			continue
		}
		if lookOfHeading.MatchString(text) && !strings.HasSuffix(text, ".") || lookOfHeading.MatchString(text) && len(text) < 60 {
			number, title := split(text)
			found = append(found, Section{Number: number, Title: title, Level: level(number), heading: i})
			continue
		}
		next := d.nextText(i)
		if len(text) < 60 && !strings.ContainsAny(text[len(text)-1:], ".,;:") && next == i+2 && text[0] >= 'A' && text[0] <= 'Z' && i > 10 {
			found = append(found, Section{Title: oneLine(text), Level: 1, heading: i})
		}
	}
	return found
}

// Find is the section with number or title name: "3.2", "§3.2", "Section
// 3.2", "Appendix A" or "Security Considerations".
func (d *Document) Find(name string) (*Section, bool) {
	name = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "§"))
	lower := strings.ToLower(name)
	for _, prefix := range []string{"section ", "sec. ", "appendix "} {
		lower = strings.TrimPrefix(lower, prefix)
	}
	number := strings.ToUpper(strings.TrimSuffix(strings.TrimSpace(lower), "."))
	for i := range d.Sections[1:] {
		if s := &d.Sections[i+1]; s.Number != "" && s.Number == number {
			return s, true
		}
	}
	for i := range d.Sections[1:] {
		if s := &d.Sections[i+1]; key(s.Title) == key(name) {
			return s, true
		}
	}
	return nil, false
}

// Text is the section's text without its heading, the common indent taken
// off. With all, its subsections come with it.
func (d *Document) Text(s *Section, all bool) string {
	end := s.own
	if all {
		end = s.end
	}
	first := s.heading + 1
	if s.Level == 0 {
		first = 0
	}
	return d.block(first, end)
}

// block is lines [first, end) without blank lines at either end, the common
// indent taken off.
func (d *Document) block(first, end int) string {
	for first < end && len(d.line(first)) == 0 {
		first++
	}
	for end > first && len(d.line(end-1)) == 0 {
		end--
	}
	common := -1
	for i := first; i < end; i++ {
		if text := d.line(i); len(text) > 0 && (common < 0 || indent(text) < common) {
			common = indent(text)
		}
	}
	size := 0
	for i := first; i < end; i++ {
		size += d.lines[i].end - d.lines[i].start + 1
	}
	out := make([]byte, 0, size)
	for i := first; i < end; i++ {
		text := d.line(i)
		if len(text) >= common && common > 0 {
			text = text[common:]
		}
		out = append(out, text...)
		if i+1 < end {
			out = append(out, '\n')
		}
	}
	return string(out)
}

// Containing is the deepest section line i is in.
func (d *Document) Containing(i int) *Section {
	at, _ := slices.BinarySearchFunc(d.Sections, i, func(s Section, line int) int { return s.heading - line })
	if at < len(d.Sections) && d.Sections[at].heading == i {
		return &d.Sections[at]
	}
	return &d.Sections[max(at-1, 0)]
}
