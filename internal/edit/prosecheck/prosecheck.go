// Package prosecheck checks the prose models write, documents and commit
// messages, against the unslop rules, as far as a fixed rule can tell, and
// fixes what needs no judgement. What it finds is a candidate: a reviewer
// rewrites the passage and leaves the words a finding is wrong about.
package prosecheck

import (
	"cmp"
	_ "embed"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

var (
	//go:embed rules.md
	rules string
	//go:embed skill.md
	skill string
	//go:embed writer.md
	writer string
	//go:embed writer-check.md
	writerCheck string
	//go:embed rewrite.md
	rewrite string
	//go:embed technical-writing.md
	technicalWriting string
)

var (
	// Rules are the unslop rules, numbered by their stable ids.
	Rules       = prompt.New("prosecheck/rules.md", rules)
	skillIntro  = prompt.New("prosecheck/skill.md", skill)
	writerIntro = prompt.New("prosecheck/writer.md", writer)
	writerOut   = prompt.New("prosecheck/writer-check.md", writerCheck)
	rewriteRole = prompt.New("prosecheck/rewrite.md", rewrite)
	// TechnicalWriting is the standard for documents, commit messages and
	// pull request descriptions, on top of the unslop rules.
	TechnicalWriting = prompt.New("prosecheck/technical-writing.md", technicalWriting)
)

// Skill is the body of the unslop skill the user runs as a slash command.
func Skill() prompt.Text { return prompt.Join(skillIntro.Text(), Rules.Text()) }

// WriterRules are what a model is told before it writes prose.
func WriterRules() prompt.Text {
	return prompt.Join(writerIntro.Text(), Rules.Text(), TechnicalWriting.Text(), writerOut.Text())
}

// RewriteRules are the system prompt of the reviewer that rewrites passages.
func RewriteRules() prompt.Text {
	return prompt.Join(rewriteRole.Text(), Rules.Text(), TechnicalWriting.Text())
}

// ruleText is each rule as rules.md states it, by its id.
var ruleText = sync.OnceValue(func() map[int]string {
	out := map[int]string{}
	ruleLine := regexp.MustCompile(`(?m)^(\d+)\. (.+)$`)
	for _, m := range ruleLine.FindAllStringSubmatch(rules, -1) {
		id, err := strconv.Atoi(m[1])
		if err != nil {
			panic(err) // the rule pattern takes digits only
		}
		out[id] = m[2]
	}
	return out
})

// Finding is one place that may break a rule.
type Finding struct {
	Path string
	Line int
	// Rule is the unslop rule's id; zero for a rule of technical writing,
	// which has none.
	Rule int
	// Says is the rule as its skill states it.
	Says string
	// Match is the words that broke it.
	Match string
}

// Name names the rule a finding breaks.
func (f Finding) Name() string {
	if f.Rule > 0 {
		return fmt.Sprintf("unslop rule %d", f.Rule)
	}
	return "technical writing"
}

func (f Finding) String() string {
	at := fmt.Sprintf("line %d", f.Line)
	if f.Path != "" {
		at = fmt.Sprintf("%s:%d", f.Path, f.Line)
	}
	return fmt.Sprintf("%s %s %q: %s", at, f.Name(), f.Match, f.Says)
}

// kind is what a text is, which decides the rules it follows: a commit
// message follows none of those for a document's voice and headings.
type kind int

const (
	document kind = iota
	message
)

const listed = 20

// List writes findings one to a line.
func List(found []Finding) string {
	var b base.TextBuffer
	for _, f := range found[:min(len(found), listed)] {
		b.Addf("- %s\n", f)
	}
	if rest := len(found) - listed; rest > 0 {
		b.Addf("- and %d more\n", rest)
	}
	return strings.TrimRight(b.String(), "\n")
}

const noteHead = "\n\nThis edit may break rules for prose; fix it now, or a reviewer rewrites it before the commit:\n"

// Note is what a tool adds to its result after it changed a file; empty when
// the change breaks no rule.
func Note(path, before, after string) string {
	found := Check(path, before, after)
	if len(found) == 0 {
		return ""
	}
	return noteHead + List(found)
}

const maxSize = 1 << 20

var proseExt = []string{".md", ".markdown", ".mdx", ".txt", ".rst", ".adoc"}

// Prose says whether path is a document people read.
func Prose(path string) bool {
	if !slices.Contains(proseExt, strings.ToLower(filepath.Ext(path))) {
		return false
	}
	for part := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		if part == "vendor" || part == "node_modules" || part == "testdata" || part == "dist" {
			return false
		}
	}
	return true
}

// Check finds what the lines a change adds to a document may break; before
// is empty for a new file.
func Check(path, before, after string) []Finding {
	if !Prose(path) || len(after) > maxSize {
		return nil
	}
	before, after = normalize(before), normalize(after)
	if before == after {
		return nil
	}
	found := check(after, added(before, after), document)
	for i := range found {
		found[i].Path = path
	}
	return found
}

// CheckText finds what a passage of a document may break.
func CheckText(text string) []Finding { return checkAll(text, document) }

// CheckMessage finds what a commit message may break.
func CheckMessage(text string) []Finding { return checkAll(text, message) }

func checkAll(text string, k kind) []Finding {
	text = normalize(text)
	all := make([]bool, strings.Count(text, "\n")+1)
	for i := range all {
		all[i] = true
	}
	return check(text, all, k)
}

func normalize(text string) string { return strings.ReplaceAll(text, "\r\n", "\n") }

// added marks the lines of after that the change from before adds.
func added(before, after string) []bool {
	marks := make([]bool, strings.Count(after, "\n")+1)
	for _, h := range edit.Lines(before, after) {
		for i := h.To; i < h.ToEnd && i < len(marks); i++ {
			marks[i] = true
		}
	}
	return marks
}

func check(text string, marks []bool, k kind) []Finding {
	var found []Finding
	all := paragraphs(text)
	headings := headingLevels(all)
	for n, p := range all {
		if !slices.Contains(marks[p.start:p.start+len(p.lines)], true) {
			continue
		}
		hits := p.hits(k)
		if k == document {
			hits = append(hits, headings[n]...)
		}
		for _, h := range hits {
			first, last := p.lineOf(h.from), p.lineOf(h.to)
			if slices.Contains(marks[first:last+1], true) {
				found = append(found, Finding{Line: first + 1, Rule: h.rule, Says: cmp.Or(h.says, ruleText()[h.rule]), Match: base.Clip(h.match, 80)})
			}
		}
	}
	slices.SortStableFunc(found, func(a, b Finding) int { return a.Line - b.Line })
	return found
}
