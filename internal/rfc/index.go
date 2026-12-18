package rfc

import (
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Entry is what the index says of one RFC.
type Entry struct {
	Number      int
	Title       string
	Authors     []string
	Month       string
	Year        int
	Pages       int
	Status      string // current status, such as PROPOSED STANDARD
	Published   string // status at publication
	Stream      string
	Area        string
	Group       string // working group
	Abstract    string
	Keywords    []string
	Formats     []string
	Obsoletes   []int
	ObsoletedBy []int
	Updates     []int
	UpdatedBy   []int
	Also        []string // the BCP, STD or FYI it is part of
	Draft       string

	// The words of the title, keywords and abstract, sorted, for search.
	titleWords, keywordWords, abstractWords []string
}

// Date is the month and year it was published.
func (e *Entry) Date() string { return strings.TrimSpace(e.Month + " " + strconv.Itoa(e.Year)) }

// HasText says whether the RFC Editor has it as plain text.
func (e *Entry) HasText() bool {
	return slices.ContainsFunc(e.Formats, func(f string) bool { return strings.EqualFold(f, "TXT") || strings.EqualFold(f, "TEXT") })
}

// Index is the RFC index.
type Index struct {
	entries map[int]*Entry
	ordered []*Entry
	// groups are the BCP, STD and FYI numbers with the RFCs that make them.
	groups map[string][]int
	// unissued are numbers the RFC Editor never used.
	unissued map[int]bool
}

// Entry is the RFC with number n.
func (x *Index) Entry(n int) (*Entry, bool) {
	e, ok := x.entries[n]
	return e, ok
}

// Unissued says whether n is a number no RFC was published under.
func (x *Index) Unissued(n int) bool { return x.unissued[n] }

// Group lists the RFCs that make up a BCP, STD or FYI, such as "BCP14".
func (x *Index) Group(name string) []int { return x.groups[name] }

// Len is how many RFCs the index has.
func (x *Index) Len() int { return len(x.ordered) }

type xmlEntry struct {
	DocID   string   `xml:"doc-id"`
	Title   string   `xml:"title"`
	Authors []string `xml:"author>name"`
	Date    struct {
		Month string `xml:"month"`
		Year  int    `xml:"year"`
	} `xml:"date"`
	Formats     []string `xml:"format>file-format"`
	Pages       int      `xml:"page-count"`
	Keywords    []string `xml:"keywords>kw"`
	Abstract    []string `xml:"abstract>p"`
	Draft       string   `xml:"draft"`
	Obsoletes   []string `xml:"obsoletes>doc-id"`
	ObsoletedBy []string `xml:"obsoleted-by>doc-id"`
	Updates     []string `xml:"updates>doc-id"`
	UpdatedBy   []string `xml:"updated-by>doc-id"`
	IsAlso      []string `xml:"is-also>doc-id"`
	Status      string   `xml:"current-status"`
	Published   string   `xml:"publication-status"`
	Stream      string   `xml:"stream"`
	Area        string   `xml:"area"`
	Group       string   `xml:"wg_acronym"`
}

// ParseIndex reads rfc-index.xml.
func ParseIndex(r io.Reader) (*Index, error) {
	x := &Index{entries: map[int]*Entry{}, groups: map[string][]int{}, unissued: map[int]bool{}}
	decoder := xml.NewDecoder(r)
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("rfc index: %w", err)
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		switch start.Name.Local {
		case "rfc-entry":
			var raw xmlEntry
			if err := decoder.DecodeElement(&raw, &start); err != nil {
				return nil, fmt.Errorf("rfc index: %w", err)
			}
			if e := raw.entry(); e != nil {
				x.entries[e.Number] = e
				x.ordered = append(x.ordered, e)
			}
		case "bcp-entry", "std-entry", "fyi-entry":
			var raw xmlEntry
			if err := decoder.DecodeElement(&raw, &start); err != nil {
				return nil, fmt.Errorf("rfc index: %w", err)
			}
			if also := numbers(raw.IsAlso); len(also) > 0 {
				x.groups[strings.ToUpper(raw.DocID)] = also
			}
		case "rfc-not-issued-entry":
			var raw xmlEntry
			if err := decoder.DecodeElement(&raw, &start); err != nil {
				return nil, fmt.Errorf("rfc index: %w", err)
			}
			if n, ok := Number(raw.DocID); ok {
				x.unissued[n] = true
			}
		}
	}
	if len(x.ordered) == 0 {
		return nil, fmt.Errorf("rfc index: no RFCs in it")
	}
	return x, nil
}

func (raw *xmlEntry) entry() *Entry {
	n, ok := Number(raw.DocID)
	if !ok {
		return nil
	}
	e := &Entry{
		Number: n, Title: oneLine(raw.Title), Authors: raw.Authors, Month: raw.Date.Month, Year: raw.Date.Year,
		Pages: raw.Pages, Status: raw.Status, Published: raw.Published, Stream: raw.Stream, Area: raw.Area,
		Group: raw.Group, Keywords: raw.Keywords, Formats: raw.Formats, Draft: raw.Draft,
		Obsoletes: numbers(raw.Obsoletes), ObsoletedBy: numbers(raw.ObsoletedBy),
		Updates: numbers(raw.Updates), UpdatedBy: numbers(raw.UpdatedBy),
	}
	for i := range raw.Abstract {
		raw.Abstract[i] = cleanAbstract(raw.Abstract[i])
	}
	e.Abstract = strings.Join(raw.Abstract, "\n\n")
	for _, id := range raw.IsAlso {
		if !strings.HasPrefix(strings.ToUpper(id), "RFC") {
			e.Also = append(e.Also, strings.ToUpper(id))
		}
	}
	e.titleWords = words(e.Title)
	e.keywordWords = words(strings.Join(e.Keywords, " "))
	e.abstractWords = words(e.Abstract)
	return e
}

// Number reads an RFC number such as 9110, "RFC 9110" or "rfc9110.txt".
func Number(s string) (int, bool) {
	s = strings.TrimSpace(strings.ToUpper(s))
	s = strings.TrimSuffix(s, ".TXT")
	s = strings.TrimSpace(strings.TrimPrefix(s, "RFC"))
	n, err := strconv.Atoi(s)
	return n, err == nil && n > 0
}

func numbers(ids []string) []int {
	var out []int
	for _, id := range ids {
		if n, ok := Number(id); ok && strings.HasPrefix(strings.ToUpper(strings.TrimSpace(id)), "RFC") {
			out = append(out, n)
		}
	}
	return out
}

// oneLine collapses runs of white space, as the index wraps its text. It
// returns s itself when there is nothing to collapse.
func oneLine(s string) string {
	clean := len(s) == 0 || s[0] != ' ' && s[len(s)-1] != ' '
	for i := 0; clean && i < len(s); i++ {
		switch s[i] {
		case '\t', '\n', '\r', '\f', '\v':
			clean = false
		case ' ':
			clean = s[i+1] != ' '
		}
	}
	if clean {
		return s
	}
	return strings.Join(strings.Fields(s), " ")
}

// escaped is what the index keeps of xml2rfc's markup: \% before a word it
// may break at a hyphen, and the space such a break leaves.
var escaped = regexp.MustCompile(`\\%(\S*?)- (\S)`)

func cleanAbstract(s string) string {
	s = escaped.ReplaceAllString(s, "$1-$2")
	return oneLine(strings.ReplaceAll(s, `\%`, ""))
}
