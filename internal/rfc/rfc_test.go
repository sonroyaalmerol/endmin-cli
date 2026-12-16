package rfc_test

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/rfc"
)

func parse(t testing.TB, n int) *rfc.Document {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "rfc"+strconv.Itoa(n)+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	return rfc.Parse(n, raw)
}

func names(d *rfc.Document) []string {
	var out []string
	for _, s := range d.Sections[1:] {
		out = append(out, s.Name())
	}
	return out
}

func section(t *testing.T, d *rfc.Document, name string) *rfc.Section {
	t.Helper()
	s, ok := d.Find(name)
	if !ok {
		t.Fatalf("RFC %d has no section %q: %q", d.Number, name, names(d))
	}
	return s
}

var pageMarks = regexp.MustCompile(`(?m)\[Page \d+\]|^RFC 8259 {2,}JSON|\f`)

func TestPageBreaksComeOutAndSplitParagraphsJoin(t *testing.T) {
	d := parse(t, 8259)
	all := d.Text(&d.Sections[0], true)
	for i := range d.Sections {
		all += d.Text(&d.Sections[i], false)
	}
	if mark := pageMarks.FindString(all); mark != "" {
		t.Fatalf("a page break is left: %q", mark)
	}
	text := d.Text(section(t, d, "4"), false)
	if !strings.Contains(text, "fail to parse the\nobject, and some implementations") {
		t.Fatalf("the paragraph a page break split was not joined:\n%s", text)
	}
}

func TestTheOldestLayoutLosesItsPageTops(t *testing.T) {
	raw := []byte("1.  INTRODUCTION\n\n  The Internet Protocol is designed for use in\n\n\n\n                                                                [Page 1]\n\f\n\n" +
		"                                                          September 1981\nInternet Protocol\nIntroduction\n\n\n\n" +
		"  interconnected systems of packet-switched computer networks.\n")
	d := rfc.Parse(791, raw)
	got := d.Text(section(t, d, "1"), false)
	if got != "The Internet Protocol is designed for use in\ninterconnected systems of packet-switched computer networks." {
		t.Fatalf("text = %q", got)
	}
}

func TestSectionsComeFromTheContents(t *testing.T) {
	d := parse(t, 8259)
	if !d.FromContents {
		t.Fatal("RFC 8259's table of contents was not used")
	}
	want := []string{"Abstract", "Status of This Memo", "Copyright Notice", "Table of Contents", "1 Introduction", "1.1 Conventions Used in This Document"}
	if got := names(d); !slices.Equal(got[:len(want)], want) {
		t.Fatalf("sections start %q", got[:len(want)])
	}
	for _, name := range []string{"Appendix A", "8.1", "Security Considerations", "§6", "Section 7"} {
		section(t, d, name)
	}
	if s := section(t, d, "8"); !strings.Contains(d.Text(s, true), "8.1.  Character Encoding") {
		t.Fatalf("§8 with its subsections lacks §8.1")
	}
	if s := section(t, d, "8"); strings.Contains(d.Text(s, false), "Character Encoding") {
		t.Fatalf("§8's own text runs into §8.1:\n%s", d.Text(s, false))
	}

	modern := parse(t, 9213)
	if !modern.FromContents || len(modern.Sections) < 8 {
		t.Fatalf("RFC 9213: %q", names(modern))
	}
}

func TestHeadingsAreFoundByTheirLookWithoutContents(t *testing.T) {
	d := parse(t, 2119)
	if d.FromContents {
		t.Fatal("RFC 2119 has no table of contents")
	}
	got := names(d)
	for _, want := range []string{"Abstract", "1 MUST", "2 MUST NOT", "6 Guidance in the use of these Imperatives", "7 Security Considerations"} {
		if !slices.Contains(got, want) {
			t.Errorf("no section %q in %q", want, got)
		}
	}
}

func TestGrammarBringsEveryRuleARuleUses(t *testing.T) {
	d := parse(t, 8259)
	rules, core, undefined, more := d.Grammar("value")
	var got []string
	for _, r := range rules {
		got = append(got, r.Name)
	}
	for _, want := range []string{"value", "object", "array", "number", "string", "member", "ws", "frac", "unescaped"} {
		if !slices.Contains(got, want) {
			t.Errorf("the grammar of value lacks %s: %q", want, got)
		}
	}
	if !slices.Equal(core, []string{"DIGIT", "HEXDIG"}) || len(undefined) > 0 || more {
		t.Errorf("core %q, undefined %q, more %v", core, undefined, more)
	}
	if rules[0].Name != "value" || rules[0].Section.Number != "3" {
		t.Errorf("the rule asked for comes first, from its section: %+v", rules[0])
	}
	if slices.Contains(d.RuleNames(), "Bray") {
		t.Error("text was read as a rule")
	}
}

func TestRequirementsAreTheSentencesWithBCP14Words(t *testing.T) {
	d := parse(t, 8259)
	if !d.UsesBCP14() {
		t.Fatal("RFC 8259 cites BCP 14")
	}
	reqs := d.Requirements(section(t, d, "8.1"), nil)
	if len(reqs) == 0 {
		t.Fatal("§8.1 states requirements")
	}
	for _, r := range reqs {
		if !strings.Contains(r.Text, r.Keywords[0]) || strings.Contains(r.Text, "\n") {
			t.Errorf("requirement %q", r.Text)
		}
	}
	first := reqs[0].Text
	if !strings.HasPrefix(first, "JSON text exchanged between systems that are not part of a closed ecosystem MUST be encoded using UTF-8") {
		t.Errorf("first requirement = %q", first)
	}
	if only := d.Requirements(nil, []string{"MUST NOT"}); slices.ContainsFunc(only, func(r rfc.Requirement) bool { return !slices.Contains(r.Keywords, "MUST NOT") }) {
		t.Error("a keyword filter let another through")
	}
	for _, r := range d.Requirements(nil, nil) {
		if strings.Contains(r.Text, "are to be interpreted as described") {
			t.Error("the BCP 14 boilerplate counts as a requirement")
		}
	}
}

func TestSearchFindsParagraphsWithEveryWord(t *testing.T) {
	d := parse(t, 8259)
	matches, total := d.Search("duplicate names", 0)
	if total == 0 || matches[0].Section.Number != "4" {
		t.Fatalf("matches %+v", matches)
	}
	if _, total := d.Search("no such words here", 0); total != 0 {
		t.Fatal("a paragraph without the words matched")
	}
}

func index(t testing.TB) *rfc.Index {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "rfc-index.xml"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}()
	x, err := rfc.ParseIndex(f)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestTheIndexKnowsWhatReplacedWhat(t *testing.T) {
	x := index(t)
	e, ok := x.Entry(7159)
	if !ok || !slices.Equal(e.ObsoletedBy, []int{8259}) {
		t.Fatalf("RFC 7159 = %+v", e)
	}
	if !slices.Equal(x.Named("BCP 14"), []int{2119, 8174}) || !slices.Equal(x.Named("rfc9110"), []int{9110}) {
		t.Fatalf("BCP 14 = %v", x.Named("BCP 14"))
	}
	if !x.Unissued(14) {
		t.Error("RFC 14 was never issued")
	}
	hits := x.Search("json data interchange", 3)
	if len(hits) == 0 || hits[0].Entry.Number != 8259 {
		t.Fatalf("search for JSON: %v", hits)
	}
	if e, _ := x.Entry(7234); strings.Contains(e.Abstract, `\%`) || strings.Contains(e.Abstract, "- level") {
		t.Errorf("the abstract keeps the index's markup: %q", e.Abstract)
	}
}

func TestErrataMatchTheirSection(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "errata.json"))
	if err != nil {
		t.Fatal(err)
	}
	errata, err := rfc.ParseErrata(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	d := parse(t, 8259)
	values := section(t, d, "3")
	in := 0
	for _, e := range errata[8259] {
		if e.In(values) && e.Standing() {
			in++
		}
	}
	if in == 0 {
		t.Fatal("the erratum against \"3.  Values\" is not one of §3")
	}
	for _, e := range errata[8259] {
		if e.In(section(t, d, "1")) && e.Section != "1" {
			t.Errorf("erratum %d of section %q counts as one of §1", e.ID, e.Section)
		}
	}
}
