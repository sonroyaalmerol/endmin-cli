package codecheck

import (
	"regexp"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/principles"
)

// A principle a fixed pattern cannot decide is still worth a look where the
// pattern finds the usual sign of breaking it. The findings are candidates:
// the reviewer reads each against the principle's text and sends the run
// back only for those that break it.

// RulePrinciple starts the rule of a finding about a principle; the
// principle's name follows.
const RulePrinciple = "principle "

// Principle is the name of the principle a finding is about; empty for
// another rule.
func (f Finding) Principle() string {
	name, _ := strings.CutPrefix(f.Rule, RulePrinciple)
	if name == f.Rule {
		return ""
	}
	return name
}

// sign is a pattern that may break a principle.
type sign struct {
	principle string
	re        func() *regexp.Regexp
	// comment reads the line as written, with its comments and strings;
	// otherwise the code alone is read.
	comment bool
	where   scope
	says    string
}

// scope is the files a sign looks at.
type scope int

const (
	anyFile scope = iota
	testsOnly
	codeOnly
)

func (s scope) covers(test bool) bool {
	return s == anyFile || (s == testsOnly) == test
}

var signs = []sign{
	{principle: principles.TestBehavior, where: testsOnly, re: base.LazyRegexp(`\.Error\(\)\s*(==|!=)|\b(Contains|HasPrefix|HasSuffix)\(\s*\w+\.Error\(\)|\b(EqualError|ErrorContains|assertRaisesRegex|toThrowError)\(|\btoThrow\(\s*["'/]|\braises\([^)]*\bmatch\s*=|\bstr\(\s*\w+\s*\)\s*==`),
		says: "asserts an error's message; assert the error type callers branch on"},
	{principle: principles.TypeSystem, re: base.LazyRegexp(`interface\s*\{\s*\}|map\[string\](any|interface)|\bfunc\b[^{]*\(\s*[^)]*\bany\b|:\s*any\b|\bas\s+any\b|(:|->)\s*Any\b`),
		says: "takes or holds an untyped value; parse it into a type at the boundary"},
	{principle: principles.TypeSystem, comment: true, re: base.LazyRegexp(`@ts-ignore|@ts-nocheck|#\s*type:\s*ignore`),
		says: "silences the type checker; fix the type instead"},
	{principle: principles.FixRootCauses, where: codeOnly, re: base.LazyRegexp(`\brecover\(\)|\btime\.Sleep\(|\b(retry|retries|maxRetries|max_retries|attempts)\b|\bexcept\s*(Exception\s*)?:`),
		says: "recovers, retries, waits or catches everything; make sure the state it handles is legitimate, or fix what produced it"},
	{principle: principles.OutcomeOriented, where: codeOnly, re: base.LazyRegexp(`(?i)\b\w*(legacy|compat|shim|backcompat)\w*\b`),
		says: "keeps compatibility code; converge on the end state unless the plan declares this step"},
	{principle: principles.ModelDomain, where: codeOnly, re: base.LazyRegexp(`\bfunc\b[^{]*\b\w+\s+bool\b[^{)]*,\s*\w+\s+bool\b|\bfunc\b[^{]*\(\s*[^)]*\b\w+\s*,\s*\w+\s+bool\b`),
		says: "takes several booleans that must agree; model the states as a type"},
}

// longChain is how many branches of one if and else chain call for a model of
// the domain instead.
const longChain = 4

var elseIf = base.LazyRegexp(`^\s*(\}\s*)?(else\s+if|elif|elsif)\b`)

func (c *check) principles() {
	for i, l := range c.now {
		if !c.added[i] {
			continue
		}
		for _, s := range signs {
			if !s.where.covers(c.test) {
				continue
			}
			text := l.code
			if s.comment {
				text = l.text
			}
			if s.re().MatchString(text) {
				c.report(i, RulePrinciple+s.principle, "%s", s.says)
			}
		}
	}
	c.chains()
}

// chains finds an if and else chain that a change grew to longChain branches.
func (c *check) chains() {
	run, grew := 0, false
	for i, l := range c.now {
		switch {
		case elseIf().MatchString(l.code):
			run++
			grew = grew || c.added[i]
			if run == longChain && grew {
				c.report(i, RulePrinciple+principles.ModelDomain, "grows an if and else chain to %d branches; put the cases in a map, a switch over a type or a state machine", longChain)
			}
		case plainIf().MatchString(l.code):
			run, grew = 1, c.added[i]
		}
	}
}
