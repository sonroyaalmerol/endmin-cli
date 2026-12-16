package rfc

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
)

// Rule is an ABNF rule an RFC defines.
type Rule struct {
	Name    string
	Text    string // as the RFC writes it, its lines with it
	Section *Section
	// Elsewhere is where a rule the RFC takes from another is defined, as
	// its prose value says, such as "see [URI], Section 3.2.3".
	Elsewhere string

	refs []string // the rules it names, folded to lower case
}

var (
	ruleStart = regexp.MustCompile(`^(\s*)([A-Za-z][A-Za-z0-9_-]*)\s*(=/|=)(?:\s+(.*)|$)`)
	// coreRules are those RFC 5234 defines for every grammar.
	coreRules = []string{"ALPHA", "BIT", "CHAR", "CR", "CRLF", "CTL", "DIGIT", "DQUOTE", "HEXDIG", "HTAB", "LF", "LWSP", "OCTET", "SP", "VCHAR", "WSP"}
)

// rules reads every ABNF rule of the text, in its order.
func (d *Document) rules() []Rule {
	d.grammarOnce.Do(func() {
		for i := 0; i < len(d.lines); i++ {
			m := ruleStart.FindSubmatch(d.line(i))
			if m == nil {
				continue
			}
			depth := len(m[1])
			end := i + 1
			for end < len(d.lines) && len(d.line(end)) > 0 && indent(d.line(end)) > depth && !ruleStart.Match(d.line(end)) {
				end++
			}
			body := slices.Clone(m[4])
			for j := i + 1; j < end; j++ {
				body = append(body, '\n')
				body = append(body, bytes.TrimSpace(d.line(j))...)
			}
			refs, ok := abnf(string(body))
			if !ok || len(bytes.TrimSpace(body)) == 0 {
				continue
			}
			rule := Rule{Name: string(m[2]), Text: d.block(i, end), Section: d.Containing(i), refs: refs}
			if prose := strings.TrimSpace(string(body)); strings.HasPrefix(prose, "<") && strings.HasSuffix(prose, ">") && strings.Count(prose, "<") == 1 {
				rule.Elsewhere = oneLine(strings.TrimPrefix(prose[1:len(prose)-1], rule.Name+","))
				rule.Elsewhere = strings.TrimSpace(rule.Elsewhere)
			}
			d.grammar = append(d.grammar, rule)
			i = end - 1
		}
	})
	return d.grammar
}

// abnf reads the right side of a rule: the rules it names, and whether it is
// ABNF at all, rather than code or prose that has an equals sign in it.
func abnf(text string) ([]string, bool) {
	var refs []string
	for i := 0; i < len(text); {
		c := text[i]
		switch {
		case c == ' ' || c == '\n' || c == '\t' || strings.IndexByte("()[]/*#", c) >= 0 || c >= '0' && c <= '9':
			i++
		case c == ';':
			// A comment runs to the end of its line.
			for i < len(text) && text[i] != '\n' {
				i++
			}
		case c == '"':
			end := strings.IndexByte(text[i+1:], '"')
			if end < 0 {
				return nil, false
			}
			i += end + 2
		case c == '<':
			end := strings.IndexByte(text[i+1:], '>')
			if end < 0 {
				return nil, false
			}
			i += end + 2
		case c == '%':
			j := i + 1
			if j < len(text) && (text[j] == 's' || text[j] == 'i') && j+1 < len(text) && text[j+1] == '"' {
				i = j
				continue
			}
			if j >= len(text) || strings.IndexByte("xXdDbB", text[j]) < 0 {
				return nil, false
			}
			j++
			for j < len(text) && (isHex(text[j]) || text[j] == '.' || text[j] == '-') {
				j++
			}
			i = j
		case c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z':
			j := i
			for j < len(text) && (isWord(text[j])) {
				j++
			}
			refs = append(refs, strings.ToLower(text[i:j]))
			i = j
		default:
			return nil, false
		}
	}
	return refs, true
}

// bare is a rule without its comments and spaces, to tell when two say the
// same.
func bare(text string) string {
	out := make([]byte, 0, len(text))
	for line := range strings.SplitSeq(text, "\n") {
		if i := strings.IndexByte(line, ';'); i >= 0 && strings.Count(line[:i], `"`)%2 == 0 {
			line = line[:i]
		}
		for _, field := range strings.Fields(line) {
			out = append(out, field...)
		}
	}
	return string(out)
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func isWord(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_'
}

// RuleNames are the names of the rules the RFC defines, sorted.
func (d *Document) RuleNames() []string {
	var names []string
	seen := map[string]bool{}
	for _, r := range d.rules() {
		if k := strings.ToLower(r.Name); !seen[k] {
			seen[k] = true
			names = append(names, r.Name)
		}
	}
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return names
}

// maxRules bounds what a grammar lookup brings: the rule and those it uses.
const maxRules = 40

// Grammar is a rule with every rule it uses, as far as this RFC defines them,
// in the order they are first used. A rule the RFC defines more than once,
// such as in its body and again in its collected ABNF, comes once for each
// different wording. core are the RFC 5234 rules it uses; undefined are those
// the RFC uses without defining; more says whether some were left out.
func (d *Document) Grammar(name string) (rules []Rule, core, undefined []string, more bool) {
	byName := map[string][]Rule{}
	for _, r := range d.rules() {
		k := strings.ToLower(r.Name)
		if !slices.ContainsFunc(byName[k], func(o Rule) bool { return bare(o.Text) == bare(r.Text) }) {
			byName[k] = append(byName[k], r)
		}
	}
	start := strings.ToLower(strings.TrimSpace(name))
	if len(byName[start]) == 0 {
		return nil, nil, nil, false
	}
	queue := []string{start}
	seen := map[string]bool{start: true}
	for len(queue) > 0 {
		k := queue[0]
		queue = queue[1:]
		defs := byName[k]
		if len(defs) == 0 {
			if upper := strings.ToUpper(k); slices.Contains(coreRules, upper) {
				core = append(core, upper)
			} else {
				undefined = append(undefined, k)
			}
			continue
		}
		if len(rules) >= maxRules {
			more = true
			continue
		}
		rules = append(rules, defs...)
		for _, def := range defs {
			for _, ref := range def.refs {
				if !seen[ref] {
					seen[ref] = true
					queue = append(queue, ref)
				}
			}
		}
	}
	slices.Sort(core)
	slices.Sort(undefined)
	return rules, core, undefined, more
}
