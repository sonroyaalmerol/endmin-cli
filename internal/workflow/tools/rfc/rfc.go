// Package rfc is the rfc tool: what any RFC says, read from the RFC Editor's
// own copies, with the reading done for the model: the section it asks for
// without page breaks, the requirements stated in BCP 14 words, the ABNF of a
// rule with the rules it uses, the errata, and which RFC replaced an old one.
package rfc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/rfc"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// Name is the tool's name.
const Name = "rfc"

const (
	// maxRead is the most text one read returns.
	maxRead = 20000
	// maxListed bounds the lines of a list: search hits, matches,
	// requirements.
	maxListed     = 60
	maxSearchHits = 10
	maxErratumLen = 1500
)

// Prompt tells a model when to use the tool.
var Prompt = prompt.New("tools/rfc", "RFCs: the {{tool \"rfc\"}} tool reads any RFC from the RFC Editor's own copies and does the reading for you. "+
	"Use it instead of quoting an RFC from memory, whenever a protocol, header, status code, format or grammar matters: "+
	"search finds RFCs by topic, info says if one was replaced, read returns one section with its errata, "+
	"requirements lists its MUST and SHOULD sentences, grammar returns a rule's ABNF with every rule it uses, "+
	"and find shows where an RFC mentions something.")

// Lending gives every workflow the tool.
func Lending() adapter.Lending {
	return adapter.Lending{Tool: Tool}
}

var (
	libraries sync.Map // of *rfc.Library by folder
	// site is where RFCs come from; tests point it elsewhere.
	site = rfc.Site
)

// Dir is where the RFCs of an agent directory are kept.
func Dir(agentDir string) string { return filepath.Join(agentDir, "rfc") }

func library(agentDir string) *rfc.Library {
	dir := Dir(agentDir)
	if l, ok := libraries.Load(dir); ok {
		return l.(*rfc.Library)
	}
	l, _ := libraries.LoadOrStore(dir, rfc.NewLibrary(dir, site))
	return l.(*rfc.Library)
}

var keywords = []string{"MUST", "MUST NOT", "REQUIRED", "SHALL", "SHALL NOT", "SHOULD", "SHOULD NOT", "RECOMMENDED", "NOT RECOMMENDED", "MAY", "OPTIONAL"}

var schema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["action"],"properties":{` +
	`"action":{"type":"string","enum":["search","info","outline","read","find","requirements","grammar","errata"],"description":` +
	`"search: RFCs about query. info: an RFC's status, what replaced it or what it replaced, errata count, abstract. ` +
	`outline: its sections. read: one section (without one: the abstract and top sections). ` +
	`find: the paragraphs of an RFC that have every word of query. requirements: its BCP 14 sentences (MUST, SHOULD, MAY...), of a section or the whole RFC. ` +
	`grammar: the ABNF of rule with every rule it uses (without rule: the rule names). errata: the errata, of a section or all."},` +
	`"rfc":{"type":"string","description":"Such as 9110, RFC 9110, BCP 14 or STD 7; for every action but search"},` +
	`"query":{"type":"string","description":"For search and find"},` +
	`"section":{"type":"string","description":"Such as 8.3, A.1, Appendix A or a title such as Security Considerations; for read, outline, requirements and errata"},` +
	`"rule":{"type":"string","description":"An ABNF rule name, for grammar"},` +
	`"keyword":{"type":"string","enum":["MUST","MUST NOT","REQUIRED","SHALL","SHALL NOT","SHOULD","SHOULD NOT","RECOMMENDED","NOT RECOMMENDED","MAY","OPTIONAL"],"description":"Only requirements with this word"},` +
	`"part":{"type":"integer","minimum":1,"description":"For a read too long for one answer: which part, as the first part says"}}}`)

type args struct {
	Action  string `json:"action"`
	RFC     string `json:"rfc"`
	Query   string `json:"query"`
	Section string `json:"section"`
	Rule    string `json:"rule"`
	Keyword string `json:"keyword"`
	Part    int    `json:"part"`
}

var description = prompt.New("tools/rfc/description", "Read RFCs from the RFC Editor: find them by topic, see whether one is obsolete, read a section, "+
	"list its requirements, get the ABNF of a rule with what it uses, and see its errata. The text comes "+
	"without page breaks and is cached, so asking again is cheap.")

var toolSpec = adapter.Register(adapter.ToolSpec{
	Name: Name, Label: "Read an RFC", Description: description.Text(), ExecutionMode: adapter.ExecutionParallel, Parameters: schema, Prompt: Prompt.Text(), Deferred: true,
})

func Tool(deps adapter.Deps) toolkit.Tool {
	return toolkit.Tool{
		Spec: toolSpec,
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var a args
			if err := toolkit.Decode(params, &a); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			text, err := (&reader{lib: library(deps.AgentDir)}).run(ctx, a)
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			return toolkit.Text(text), nil
		},
	}
}

type reader struct {
	lib   *rfc.Library
	index *rfc.Index
}

func (r *reader) run(ctx context.Context, a args) (string, error) {
	index, err := r.lib.Index(ctx)
	if err != nil {
		return "", fmt.Errorf("the RFC index could not be read: %w", err)
	}
	r.index = index
	if a.Action == "search" {
		return r.search(a.Query)
	}
	if strings.TrimSpace(a.RFC) == "" {
		return "", errors.New("say which RFC, such as rfc: \"9110\"")
	}
	if a.Action == "info" {
		return r.info(ctx, a.RFC)
	}
	entry, err := r.one(a.RFC)
	if err != nil {
		return "", err
	}
	if a.Action == "errata" {
		return r.errata(ctx, entry, a.Section)
	}
	if !entry.HasText() {
		return "", fmt.Errorf("RFC %d has no plain text (only %s); info has what the index says of it", entry.Number, strings.Join(entry.Formats, ", "))
	}
	doc, err := r.lib.Document(ctx, entry.Number)
	if err != nil {
		return "", fmt.Errorf("RFC %d could not be read: %w", entry.Number, err)
	}
	switch a.Action {
	case "outline":
		return r.outline(entry, doc, a.Section)
	case "read":
		return r.read(ctx, entry, doc, a.Section, a.Part)
	case "find":
		return r.find(entry, doc, a.Query)
	case "requirements":
		return r.requirements(entry, doc, a.Section, a.Keyword)
	case "grammar":
		return r.grammar(entry, doc, a.Rule)
	}
	return "", fmt.Errorf("unknown action %q", a.Action)
}

// one is the single RFC name stands for.
func (r *reader) one(name string) (*rfc.Entry, error) {
	numbers, err := r.resolve(name)
	if err != nil {
		return nil, err
	}
	if len(numbers) > 1 {
		return nil, fmt.Errorf("%s is %s: name one of them", strings.ToUpper(strings.TrimSpace(name)), r.list(numbers))
	}
	entry, _ := r.index.Entry(numbers[0])
	return entry, nil
}

func (r *reader) resolve(name string) ([]int, error) {
	named := r.index.Named(name)
	var known []int
	for _, n := range named {
		if _, ok := r.index.Entry(n); ok {
			known = append(known, n)
		}
	}
	if len(known) > 0 {
		return known, nil
	}
	n, ok := rfc.Number(name)
	switch {
	case !ok:
		return nil, fmt.Errorf("%q names no RFC: give a number such as 9110, or BCP 14; search finds one by topic", name)
	case r.index.Unissued(n):
		return nil, fmt.Errorf("RFC %d was never issued", n)
	}
	return nil, fmt.Errorf("the index has no RFC %d", n)
}

func (r *reader) list(numbers []int) string {
	parts := make([]string, len(numbers))
	for i, n := range numbers {
		parts[i] = "RFC " + strconv.Itoa(n)
		if e, ok := r.index.Entry(n); ok {
			parts[i] += " (" + e.Title + ")"
		}
	}
	return strings.Join(parts, ", ")
}

func status(s string) string {
	words := strings.Fields(strings.ToLower(s))
	for i, w := range words {
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}

// replaced is the warning for an obsolete RFC, or nothing.
func (r *reader) replaced(e *rfc.Entry) string {
	if len(e.ObsoletedBy) == 0 {
		return ""
	}
	return fmt.Sprintf("RFC %d is obsolete: %s replaced it. Read that unless the old text is what you need.\n\n", e.Number, joinNumbers(e.ObsoletedBy))
}

func (r *reader) search(query string) (string, error) {
	if strings.TrimSpace(query) == "" {
		return "", errors.New("search needs a query")
	}
	hits := r.index.Search(query, 0)
	if len(hits) == 0 {
		return fmt.Sprintf("No RFC matches %q. Fewer or other words may find one.", query), nil
	}
	var b base.TextBuffer
	b.Addf("%d RFCs match %q", len(hits), query)
	if len(hits) > maxSearchHits {
		b.Addf("; the best %d", maxSearchHits)
		hits = hits[:maxSearchHits]
	}
	b.Add(":\n")
	for _, h := range hits {
		e := h.Entry
		b.Addf("\nRFC %d  %s\n  %s, %s", e.Number, e.Title, status(e.Status), e.Date())
		if len(e.ObsoletedBy) > 0 {
			b.Addf("; obsoleted by %s", joinNumbers(e.ObsoletedBy))
		}
		if first := firstSentence(e.Abstract); first != "" {
			b.Addf("\n  %s", first)
		}
		b.Add("\n")
	}
	return b.String(), nil
}

func joinNumbers(numbers []int) string {
	parts := make([]string, len(numbers))
	for i, n := range numbers {
		parts[i] = "RFC " + strconv.Itoa(n)
	}
	return strings.Join(parts, ", ")
}

func firstSentence(text string) string {
	if i := strings.Index(text, ". "); i > 0 {
		text = text[:i+1]
	}
	if len(text) > 200 {
		cut := strings.LastIndexByte(text[:200], ' ')
		text = text[:max(cut, 0)] + "…"
	}
	return text
}

func (r *reader) info(ctx context.Context, name string) (string, error) {
	numbers, err := r.resolve(name)
	if err != nil {
		return "", err
	}
	var b base.TextBuffer
	if len(numbers) > 1 {
		b.Addf("%s is made of %d RFCs.\n\n", strings.ToUpper(strings.TrimSpace(name)), len(numbers))
	}
	errata, errataErr := r.lib.Errata(ctx)
	for i, n := range numbers {
		e, _ := r.index.Entry(n)
		if i > 0 {
			b.Add("\n---\n\n")
		}
		b.Add(r.replaced(e))
		b.Addf("RFC %d: %s\n", e.Number, e.Title)
		b.Addf("Status: %s", status(e.Status))
		if !strings.EqualFold(e.Status, e.Published) && e.Published != "" {
			b.Addf(" (published as %s)", status(e.Published))
		}
		if len(e.Also) > 0 {
			b.Addf(", part of %s", strings.Join(e.Also, ", "))
		}
		b.Addf("\nPublished: %s, %d pages", e.Date(), e.Pages)
		if e.Stream != "" {
			b.Addf(", %s stream", e.Stream)
		}
		if e.Group != "" && e.Group != "NON WORKING GROUP" {
			b.Addf(", %s working group", e.Group)
		}
		b.Addf("\nAuthors: %s\n", strings.Join(e.Authors, "; "))
		for _, rel := range []struct {
			label   string
			numbers []int
		}{{"Obsoleted by", e.ObsoletedBy}, {"Obsoletes", e.Obsoletes}, {"Updated by", e.UpdatedBy}, {"Updates", e.Updates}} {
			if len(rel.numbers) > 0 {
				b.Addf("%s: %s\n", rel.label, r.list(rel.numbers))
			}
		}
		switch {
		case errataErr != nil:
			b.Addf("Errata: could not be read (%v)\n", errataErr)
		default:
			b.Add(errataCount(errata[e.Number]))
		}
		if len(e.Keywords) > 0 {
			b.Addf("Keywords: %s\n", strings.Join(e.Keywords, ", "))
		}
		if e.Abstract != "" {
			b.Addf("\nAbstract:\n%s\n", e.Abstract)
		}
		if !e.HasText() {
			b.Addf("\nIt has no plain text, only %s, so only this is known of it.\n", strings.Join(e.Formats, ", "))
		}
	}
	return b.String(), nil
}

func errataCount(errata []rfc.Erratum) string {
	if len(errata) == 0 {
		return "Errata: none\n"
	}
	counts := map[string]int{}
	var order []string
	for _, e := range errata {
		if counts[e.Status] == 0 {
			order = append(order, e.Status)
		}
		counts[e.Status]++
	}
	slices.Sort(order)
	parts := make([]string, len(order))
	for i, s := range order {
		parts[i] = fmt.Sprintf("%d %s", counts[s], strings.ToLower(s))
	}
	return "Errata: " + strings.Join(parts, ", ") + " (the errata action shows them)\n"
}

func (r *reader) section(doc *rfc.Document, name string) (*rfc.Section, error) {
	if s, ok := doc.Find(name); ok {
		return s, nil
	}
	var near []string
	lower := strings.ToLower(strings.TrimSpace(name))
	for i := range doc.Sections[1:] {
		s := &doc.Sections[i+1]
		if strings.Contains(strings.ToLower(s.Title), lower) || s.Number != "" && strings.HasPrefix(s.Number, strings.ToUpper(lower)) {
			near = append(near, s.Name())
		}
		if len(near) == 8 {
			break
		}
	}
	if len(near) > 0 {
		return nil, fmt.Errorf("RFC %d has no section %q; did you mean: %s", doc.Number, name, strings.Join(near, "; "))
	}
	return nil, fmt.Errorf("RFC %d has no section %q; outline lists its sections", doc.Number, name)
}

func (r *reader) outline(e *rfc.Entry, doc *rfc.Document, under string) (string, error) {
	sections := doc.Sections[1:]
	if under != "" {
		s, err := r.section(doc, under)
		if err != nil {
			return "", err
		}
		first := slices.IndexFunc(doc.Sections, func(o rfc.Section) bool { return o.Name() == s.Name() && o.Level == s.Level })
		end := first + 1
		for end < len(doc.Sections) && doc.Sections[end].Level > s.Level {
			end++
		}
		sections = doc.Sections[first:end]
	}
	var b base.TextBuffer
	b.Add(r.replaced(e))
	b.Addf("RFC %d: %s — %d sections", e.Number, e.Title, len(sections))
	if !doc.FromContents {
		b.Add(" (found by their headings: it has no table of contents)")
	}
	b.Add("\n\n")
	for _, s := range sections {
		b.Addf("%s%s (%d lines)\n", strings.Repeat("  ", max(s.Level-1, 0)), s.Name(), s.Lines())
	}
	return b.String(), nil
}

func (r *reader) read(ctx context.Context, e *rfc.Entry, doc *rfc.Document, name string, part int) (string, error) {
	var b base.TextBuffer
	b.Add(r.replaced(e))
	if name == "" {
		b.Addf("RFC %d: %s (%s, %s)\n\n", e.Number, e.Title, status(e.Status), e.Date())
		if e.Abstract != "" {
			b.Addf("Abstract:\n%s\n\n", e.Abstract)
		}
		b.Add("Sections (read one by its number; outline lists them all):\n")
		for _, s := range doc.Sections[1:] {
			if s.Level == 1 {
				b.Addf("%s (%d lines)\n", s.Name(), s.Lines())
			}
		}
		return b.String(), nil
	}
	s, err := r.section(doc, name)
	if err != nil {
		return "", err
	}
	b.Addf("RFC %d §%s\n\n", e.Number, s.Name())
	text := doc.Text(s, true)
	var rest []rfc.Section
	if len(text) > maxRead {
		// Too long with its subsections: its own text, and what is below it.
		text = doc.Text(s, false)
		rest = subsections(doc, s)
	}
	parts := split(text, maxRead)
	if part < 1 {
		part = 1
	}
	if part > len(parts) {
		return "", fmt.Errorf("§%s has %d parts", s.Name(), len(parts))
	}
	b.Add(parts[part-1])
	b.Add("\n")
	if len(parts) > 1 {
		b.Addf("\n[Part %d of %d of this section's own text; part %d continues it.]\n", part, len(parts), min(part+1, len(parts)))
	}
	if len(rest) > 0 && part == len(parts) {
		b.Add("\nIts subsections, too long to come with it; read each by its number:\n")
		for _, sub := range rest {
			b.Addf("%s%s (%d lines)\n", strings.Repeat("  ", sub.Level-s.Level-1), sub.Name(), sub.Lines())
		}
	}
	if errata, err := r.lib.Errata(ctx); err == nil {
		b.Add(sectionErrata(errata[e.Number], s))
	}
	return b.String(), nil
}

// subsections are those below s.
func subsections(doc *rfc.Document, s *rfc.Section) []rfc.Section {
	at := slices.IndexFunc(doc.Sections, func(o rfc.Section) bool { return o.Name() == s.Name() && o.Level == s.Level })
	var out []rfc.Section
	for i := at + 1; i < len(doc.Sections) && doc.Sections[i].Level > s.Level; i++ {
		out = append(out, doc.Sections[i])
	}
	return out
}

// split cuts text into parts of at most size at paragraph breaks, or at line
// breaks for a paragraph longer than that.
func split(text string, size int) []string {
	var parts []string
	for len(text) > size {
		cut := strings.LastIndex(text[:size], "\n\n")
		if cut <= 0 {
			cut = strings.LastIndexByte(text[:size], '\n')
		}
		if cut <= 0 {
			cut = size
		}
		parts = append(parts, strings.TrimRight(text[:cut], "\n"))
		text = strings.TrimLeft(text[cut:], "\n")
	}
	return append(parts, text)
}

func sectionErrata(errata []rfc.Erratum, s *rfc.Section) string {
	var b base.TextBuffer
	any := false
	for i := range errata {
		e := &errata[i]
		if !e.Standing() || !e.In(s) {
			continue
		}
		if !any {
			b.Addf("\nErrata reported against §%s:\n", s.Name())
			any = true
		}
		b.Add(erratum(e))
	}
	return b.String()
}

func erratum(e *rfc.Erratum) string {
	var b base.TextBuffer
	b.Addf("\nErratum %d: %s, %s", e.ID, e.Type, e.Status)
	if e.Section != "" {
		b.Addf(", section %s", e.Section)
	}
	b.Addf(", reported %s\n", e.Submitted)
	if !strings.EqualFold(e.Status, "Verified") {
		b.Add("(Not verified: the correction may be wrong.)\n")
	}
	for _, field := range []struct{ label, text string }{{"It says", e.Original}, {"It should say", e.Corrected}, {"Notes", e.Notes}} {
		if strings.TrimSpace(field.text) != "" {
			b.Addf("%s:\n%s\n", field.label, clip(field.text, maxErratumLen))
		}
	}
	return b.String()
}

func clip(text string, size int) string {
	if len(text) <= size {
		return text
	}
	return text[:strings.LastIndexByte(text[:size], ' ')+1] + "…"
}

func (r *reader) find(e *rfc.Entry, doc *rfc.Document, query string) (string, error) {
	if strings.TrimSpace(query) == "" {
		return "", errors.New("find needs a query")
	}
	matches, total := doc.Search(query, maxListed)
	var b base.TextBuffer
	b.Add(r.replaced(e))
	if total == 0 {
		b.Addf("RFC %d has no paragraph with every word of %q.", e.Number, query)
		return b.String(), nil
	}
	b.Addf("RFC %d: %d paragraphs have every word of %q", e.Number, total, query)
	if total > len(matches) {
		b.Addf("; the first %d", len(matches))
	}
	b.Add(":\n")
	for _, m := range matches {
		b.Addf("\n§%s:\n%s\n", m.Section.Name(), m.Text)
	}
	return b.String(), nil
}

func (r *reader) requirements(e *rfc.Entry, doc *rfc.Document, name, keyword string) (string, error) {
	var s *rfc.Section
	if name != "" {
		var err error
		if s, err = r.section(doc, name); err != nil {
			return "", err
		}
	}
	var only []string
	if keyword != "" {
		if !slices.Contains(keywords, strings.ToUpper(keyword)) {
			return "", fmt.Errorf("keyword must be one of %s", strings.Join(keywords, ", "))
		}
		only = []string{strings.ToUpper(keyword)}
	}
	found := doc.Requirements(s, only)
	var b base.TextBuffer
	b.Add(r.replaced(e))
	where := fmt.Sprintf("RFC %d", e.Number)
	if s != nil {
		where += " §" + s.Name()
	}
	if !doc.UsesBCP14() {
		b.Addf("RFC %d does not say that its capitals are those of BCP 14 (RFC 2119), so a MUST in it may not be a formal requirement.\n\n", e.Number)
	}
	if len(found) == 0 {
		b.Addf("%s states no requirement in BCP 14 words%s.", where, keywordNote(keyword))
		return b.String(), nil
	}
	b.Addf("%s: %d requirements%s", where, len(found), keywordNote(keyword))
	if len(found) > maxListed {
		b.Addf("; the first %d (ask for a subsection or a keyword for the rest)", maxListed)
		found = found[:maxListed]
	}
	b.Add(":\n")
	last := ""
	for _, req := range found {
		if name := req.Section.Name(); name != last {
			b.Addf("\n§%s\n", name)
			last = name
		}
		b.Addf("- [%s] %s\n", strings.Join(req.Keywords, ", "), req.Text)
	}
	return b.String(), nil
}

func keywordNote(keyword string) string {
	if keyword == "" {
		return ""
	}
	return " with " + strings.ToUpper(keyword)
}

func (r *reader) grammar(e *rfc.Entry, doc *rfc.Document, name string) (string, error) {
	var b base.TextBuffer
	b.Add(r.replaced(e))
	names := doc.RuleNames()
	if len(names) == 0 {
		b.Addf("RFC %d defines no ABNF rules.", e.Number)
		return b.String(), nil
	}
	if strings.TrimSpace(name) == "" {
		b.Addf("RFC %d defines %d ABNF rules:\n%s\n", e.Number, len(names), strings.Join(names, ", "))
		return b.String(), nil
	}
	rules, core, undefined, more := doc.Grammar(name)
	if len(rules) == 0 {
		var near []string
		for _, n := range names {
			if strings.Contains(strings.ToLower(n), strings.ToLower(name)) {
				near = append(near, n)
			}
		}
		if len(near) > 0 {
			return "", fmt.Errorf("RFC %d defines no rule %q; rules with that in their name: %s", e.Number, name, strings.Join(near, ", "))
		}
		return "", fmt.Errorf("RFC %d defines no rule %q; grammar without a rule lists them", e.Number, name)
	}
	b.Addf("RFC %d: the ABNF of %s, with the rules it uses as this RFC defines them:\n", e.Number, rules[0].Name)
	var elsewhere []string
	last := ""
	for _, rule := range rules {
		if rule.Elsewhere != "" {
			elsewhere = append(elsewhere, rule.Name+": "+rule.Elsewhere)
		}
		if section := rule.Section.Name(); section != last {
			b.Addf("\n; §%s\n", section)
			last = section
		}
		b.Add(rule.Text)
		b.Add("\n")
	}
	if more {
		b.Addf("\n(More rules are used than fit here; ask for one of those above by name.)\n")
	}
	if len(elsewhere) > 0 {
		b.Addf("\nDefined in other documents:\n- %s\n", strings.Join(elsewhere, "\n- "))
	}
	if len(core) > 0 {
		b.Addf("\nCore rules of RFC 5234 it uses: %s\n", strings.Join(core, ", "))
	}
	if len(undefined) > 0 {
		b.Addf("\nUsed but not defined in RFC %d (they come from the documents it cites): %s\n", e.Number, strings.Join(undefined, ", "))
	}
	return b.String(), nil
}

func (r *reader) errata(ctx context.Context, e *rfc.Entry, name string) (string, error) {
	all, err := r.lib.Errata(ctx)
	if err != nil {
		return "", fmt.Errorf("the errata could not be read: %w", err)
	}
	var s *rfc.Section
	if name != "" {
		doc, err := r.lib.Document(ctx, e.Number)
		if err != nil {
			return "", err
		}
		if s, err = r.section(doc, name); err != nil {
			return "", err
		}
	}
	var b base.TextBuffer
	rejected, shown := 0, 0
	for i := range all[e.Number] {
		x := &all[e.Number][i]
		if !x.In(s) {
			continue
		}
		if !x.Standing() {
			rejected++
			continue
		}
		if shown == maxListed {
			b.Addf("\n(More errata than fit here; ask for those of one section.)\n")
			break
		}
		shown++
		b.Add(erratum(x))
	}
	where := fmt.Sprintf("RFC %d", e.Number)
	if s != nil {
		where += " §" + s.Name()
	}
	head := fmt.Sprintf("%s: %d errata", where, shown)
	if rejected > 0 {
		head += fmt.Sprintf(" (and %d rejected, not shown)", rejected)
	}
	if shown == 0 {
		return r.replaced(e) + head + ".", nil
	}
	return r.replaced(e) + head + ":\n" + b.String(), nil
}
