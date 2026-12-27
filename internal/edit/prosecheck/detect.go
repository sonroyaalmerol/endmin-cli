package prosecheck

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

type hit struct {
	from, to int
	rule     int
	// says is the rule of technical writing it breaks, when rule is zero.
	says  string
	match string
}

// pattern finds a rule's words; skip leaves out paragraphs it does not read,
// and a habit is a pattern only when it comes that often in one paragraph.
// A rule of technical writing has no id and says what it is; one for a
// document's voice leaves commit messages alone.
type pattern struct {
	rule     int
	says     string
	re       func() *regexp.Regexp
	skip     func(p paragraph) bool
	habit    int
	document bool
}

func words(list string) string { return `(?i)\b(?:` + list + `)\b` }

func inHeading(p paragraph) bool { return p.heading }

var patterns = []pattern{
	{rule: 3, re: base.LazyRegexp(`(?i),\s+(?:thus\s+|thereby\s+)?(?:highlighting|ensuring|showcasing|underscoring|emphasizing|emphasising|reflecting|demonstrating|fostering|enhancing|solidifying|cementing|contributing to|paving the way|making it easier|allowing for|reinforcing|signaling|signalling)\b[^.!?\n]*[.!?]`)},
	{rule: 5, re: base.LazyRegexp(`(?i)\b(?:(?:many|some|most)\s+)?(?:experts|studies|researchers|observers|critics|analysts|people|developers)\s+(?:believe|say|suggest|argue|agree|claim|feel|note)\b|\bit is (?:widely|commonly|generally) (?:believed|known|accepted|agreed)\b`)},
	{rule: 7, re: base.LazyRegexp(words(`additionally|crucial(?:ly)?|delv(?:e|es|ed|ing)|enhanc(?:e|es|ed|ing|ement|ements)|foster(?:s|ed|ing)?|landscapes?|pivotal|showcas(?:e|es|ed|ing)|testament|underscor(?:e|es|ed|ing)|vibrant`))},
	{rule: 8, re: base.LazyRegexp(words(`serv(?:es|ed|ing) as|stands? as|stood as|boasts?|boasted|boasting|(?:it|which|that|this) features`))},
	{rule: 9, re: base.LazyRegexp(`(?i)\b(?:not|isn't|aren't|wasn't|doesn't)\s+(?:just|only|merely|simply)\b[^.!?\n]{0,120}?\bbut\b`)},
	{rule: 13, re: base.LazyRegexp(`[\x{2014}\x{2013}]|\w\s+-{1,2}\s+\w|\w--\w`)},
	{rule: 15, re: base.LazyRegexp(`[\w,;]\s+\*\*(?:[A-Z][A-Za-z0-9]*|[A-Z0-9]{2,})\*\*`), habit: 2},
	{rule: 18, re: base.LazyRegexp(`[\x{1F300}-\x{1FAFF}\x{2600}-\x{27BF}\x{2B50}\x{2B55}\x{2B06}\x{2B07}\x{2B05}\x{2934}\x{2935}\x{3030}\x{303D}\x{1F004}\x{1F0CF}]`)},
	{rule: 19, re: base.LazyRegexp(`[\x{2018}\x{2019}\x{201C}\x{201D}]`)},
	{rule: 20, re: base.LazyRegexp(`(?i)\b(?:i hope (?:this|that) helps|hope (?:this|that) helps|let me know if|feel free to|happy to help|don't hesitate to|do not hesitate to|i'd be happy to|is there anything else)\b`)},
	{rule: 22, re: base.LazyRegexp(`(?i)^\s*(?:great question|good question|certainly|absolutely|of course|you're (?:absolutely )?right|excellent|great catch|sure thing)\b[!,.]`)},
	{rule: 23, re: base.LazyRegexp(words(`in order to|it is important to note that|it's important to note that|it is worth noting that|it's worth noting that|it should be noted that|due to the fact that|at this point in time|for all intents and purposes|needless to say`))},
	{rule: 25, re: base.LazyRegexp(`(?i)(?:^|[.!?]\s+)(?:in conclusion|in summary|to sum up|overall|ultimately|all in all),|\b(?:the future looks bright|exciting times|only time will tell|a step in the right direction)\b`)},
	{rule: 26, re: base.LazyRegexp(words(`substrates?|wedges?|vectors?|nexus|primitives?|harness(?:es)?|surfaces?|scaffolding|paradigms?|ratchets?|north stars?|flywheels?`))},
	{rule: 29, re: base.LazyRegexp(`(?i)\b(?:is|are|was|were|be|been|being)\s+(?:\w+ly\s+)?\w+(?:ed|en)\s+by\b`)},
	{rule: 30, re: base.LazyRegexp(words(`very|really|extremely|highly|significantly|incredibly|truly|basically|actually|seamlessly|effortlessly|greatly|quite|totally|literally|deeply|vastly|remarkably`))},
	{rule: 31, re: base.LazyRegexp(words(`utili[sz](?:e|es|ed|ing|ation)|leverag(?:e|es|ed|ing)|make use of|makes use of|made use of`))},
	{rule: 33, re: base.LazyRegexp(`(?i)\s(?:->|=>|<-|\x{2192}|\x{2190}|\x{21D2})\s|\b(?:e\.g\.|i\.e\.|etc\.|w/o?|b/c|approx\.|vs\.)`), skip: inHeading},
}

// hits are what may break a rule in the paragraph.
func (p paragraph) hits(k kind) []hit {
	var out []hit
	for _, pat := range slices.Concat(patterns, technical) {
		if pat.skip != nil && pat.skip(p) || pat.document && k != document {
			continue
		}
		found := pat.re().FindAllStringIndex(p.text, -1)
		if len(found) < pat.habit {
			continue
		}
		for _, at := range found {
			out = append(out, hit{from: at[0], to: at[1], rule: pat.rule, says: pat.says, match: strings.TrimSpace(p.raw[at[0]:at[1]])})
		}
	}
	out = append(out, p.boldLabels()...)
	out = append(out, p.titleCase()...)
	if !p.heading && !p.table {
		out = append(out, p.sentences()...)
		out = append(out, p.openers()...)
	}
	return out
}

var boldLabel = base.LazyRegexp(`^\s*(?:[-*+]\s+|\d+[.)]\s+)?\*\*([^*]+?)(?::\*\*|\*\*:)\s*(.*)$`)

// boldLabels finds a bold label and colon whose line says it again.
func (p paragraph) boldLabels() []hit {
	first := p.lines[0]
	m := boldLabel().FindStringSubmatch(first)
	if m == nil {
		return nil
	}
	label := strings.Fields(strings.ToLower(m[1]))
	rest := strings.Fields(strings.ToLower(m[2]))
	for _, word := range rest[:min(len(rest), 4)] {
		word = strings.Trim(word, ".,;:!?")
		for _, l := range label {
			if len(l) > 3 && strings.HasPrefix(word, l[:len(l)-1]) {
				return []hit{{from: 0, to: len(first), rule: 16, match: "**" + m[1] + ":**"}}
			}
		}
	}
	return nil
}

var smallWords = map[string]bool{"a": true, "an": true, "the": true, "and": true, "or": true, "but": true, "for": true, "nor": true, "of": true, "on": true, "in": true, "to": true, "at": true, "by": true, "with": true, "from": true, "as": true, "into": true, "vs": true}

// titleCase finds a heading that capitalizes most of its words.
func (p paragraph) titleCase() []hit {
	if !p.heading {
		return nil
	}
	text := headingRe().ReplaceAllString(p.lines[0], "")
	fields := strings.Fields(text)
	capital, lower := 0, 0
	for _, w := range fields[min(1, len(fields)):] {
		w = strings.Trim(w, `"'()[],.:;!?*_`)
		r := []rune(w)
		switch {
		case len(r) == 0 || smallWords[strings.ToLower(w)] || !unicode.IsLetter(r[0]) || masked(w):
		case isAcronym(w):
		case unicode.IsUpper(r[0]):
			capital++
		default:
			lower++
		}
	}
	if capital >= 2 && lower == 0 {
		return []hit{{from: 0, to: len(p.lines[0]), rule: 17, match: strings.TrimSpace(headingRe().ReplaceAllString(p.source[0], ""))}}
	}
	return nil
}

func masked(w string) bool { return strings.Trim(w, "x_") == "" }

func isAcronym(w string) bool {
	upper := 0
	for _, r := range w {
		if unicode.IsUpper(r) {
			upper++
		}
	}
	return upper > 1
}

const (
	// longSentence is how many words make a sentence the reader rereads:
	// technical writing's limit, which is stricter than unslop's.
	longSentence = 25
	// instructionWords is the same for a step of a procedure. The check
	// cannot tell a step from another sentence, so it is in the prompt only.
	instructionWords = 20
	// hedgesAllowed is how many hedges one sentence may carry.
	hedgesAllowed = 1
)

var (
	sentenceEnd = base.LazyRegexp(`[.!?]+["')\]]*(?:\s+|$)`)
	hedge       = base.LazyRegexp(words(`may|might|could|perhaps|possibly|potentially|likely|arguably|somewhat|probably|presumably|seemingly|apparently`))
)

// sentences finds sentences that run long or hedge more than once.
func (p paragraph) sentences() []hit {
	var out []hit
	from := 0
	ends := append(sentenceEnd().FindAllStringIndex(p.text, -1), []int{len(p.text), len(p.text)})
	for _, end := range ends {
		if end[0] < from {
			continue
		}
		sentence := p.text[from:end[0]]
		if n := len(strings.Fields(sentence)); n > longSentence {
			out = append(out, hit{from: from, to: end[0], rule: 28, match: firstWords(p.raw[from:end[0]])})
		}
		if found := hedge().FindAllString(sentence, -1); len(found) > hedgesAllowed {
			out = append(out, hit{from: from, to: end[0], rule: 24, match: strings.Join(found, ", ")})
		}
		from = end[1]
	}
	return out
}

func firstWords(sentence string) string {
	fields := strings.Fields(sentence)
	return strings.Join(fields[:min(len(fields), 8)], " ") + "..."
}
