package scan

import (
	_ "embed"
	"encoding/json"
	"regexp"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// The provider rules come from betterleaks (MIT, see rules/LICENSE.betterleaks);
// rules/update.py rebuilds the file from a release.
//
//go:embed rules/betterleaks.json
var betterleaks []byte

// providerRule recognises the keys of one service.
type providerRule struct {
	ID       string   `json:"id"`
	Regex    string   `json:"regex"`
	Keywords []string `json:"keywords"`
	Entropy  float64  `json:"entropy"`
	Group    int      `json:"group"`

	// pattern compiles on first use: a session meets few of the services.
	pattern func() *regexp.Regexp
}

// providers are the rules and the automaton that says in one pass which of
// them a text can match at all.
type providers struct {
	rules    []providerRule
	keywords *automaton
}

var loadProviders = sync.OnceValue(func() *providers {
	var file struct {
		Rules []providerRule `json:"rules"`
	}
	if err := json.Unmarshal(betterleaks, &file); err != nil {
		panic("scan: embedded rules: " + err.Error()) // fixed at build time; a test reads them all
	}
	p := &providers{rules: file.Rules}
	keywords := make([][]string, len(p.rules), len(p.rules)+len(formats)+len(words))
	for i := range p.rules {
		r := &p.rules[i]
		r.pattern = base.LazyRegexp(r.Regex)
		keywords[i] = r.Keywords
	}
	// Share one pass across provider keywords, format hints and name stems.
	for i := range formats {
		keywords = append(keywords, formats[i].hints)
	}
	for _, word := range words {
		keywords = append(keywords, []string{word})
	}
	p.keywords = newAutomaton(keywords)
	return p
})

// value is the span of the secret in a match of r: the group the rule names,
// else its first group that matched, else all of it.
func (r *providerRule) value(m []int) (start, end int) {
	if r.Group > 0 && 2*r.Group+1 < len(m) && m[2*r.Group] >= 0 {
		return m[2*r.Group], m[2*r.Group+1]
	}
	for g := 2; g+1 < len(m); g += 2 {
		if m[g] >= 0 && m[g+1] > m[g] {
			return m[g], m[g+1]
		}
	}
	return m[0], m[1]
}

// name turns github-pat or aws-secret-key.2 into github_pat, aws_secret_key.
func (r *providerRule) name() string {
	service, _, _ := strings.Cut(r.ID, ".")
	return Identifier(service)
}

func (r *providerRule) kind() string {
	service, _, _ := strings.Cut(r.ID, ".")
	return strings.ReplaceAll(service, "-", " ")
}

// Windows around a keyword in which its rule is tried. A key sits next to the
// word that names it, and minified files have lines of megabytes.
const (
	windowBefore = 256
	windowAfter  = 4096
)

// window is the part of text to try a rule on for a keyword ending at at: its
// line and the next one, cut to the limits above.
func window(text string, at int) (from, to int) {
	low := max(at-windowBefore, 0)
	from = low + strings.LastIndexByte(text[low:at], '\n') + 1
	to = min(at+windowAfter, len(text))
	if n := strings.IndexByte(text[at:to], '\n'); n >= 0 {
		rest := text[at+n+1 : to]
		if n2 := strings.IndexByte(rest, '\n'); n2 >= 0 {
			to = at + n + 1 + n2
		}
	}
	return from, to
}

// scan reports the keys of known services in text.
func (p *providers) scan(text string, report func(start, end int, r *providerRule), line func(int, int)) (hinted [len(formats)]bool) {
	lineEnd := 0
	// tried is, per rule, how far it was already tried; most texts need none.
	var tried map[uint16]int
	for pos, state := 0, 0; ; {
		groups, at, after := p.keywords.advance(text, pos, state)
		if groups == nil {
			return
		}
		pos, state = at, after
		for _, group := range groups {
			if index := int(group) - len(p.rules); index >= 0 {
				if index < len(formats) {
					// The automaton folds ASCII case, but format hints are exact.
					if !hinted[index] {
						for _, hint := range formats[index].hints {
							if strings.HasSuffix(text[:at], hint) {
								hinted[index] = true
								break
							}
						}
					}
					continue
				}
				if at <= lineEnd {
					continue
				}
				word := words[index-len(formats)]
				start := at - len(word)
				if word == "key" && !ownedKey(text[max(start-12, 0):start]) {
					continue
				}
				from := lineEnd + strings.LastIndexByte(text[lineEnd:start], '\n') + 1
				lineEnd = len(text)
				if n := strings.IndexByte(text[at:], '\n'); n >= 0 {
					lineEnd = at + n
				}
				line(from, lineEnd)
				continue
			}
			from, to := window(text, at)
			if done := tried[group]; done >= to {
				continue
			} else if tried == nil {
				tried = make(map[uint16]int, 8)
			}
			tried[group] = to
			r := &p.rules[group]
			for _, m := range r.pattern().FindAllStringSubmatchIndex(text[from:to], -1) {
				start, end := r.value(m)
				if value := text[from+start : from+end]; !dummy().MatchString(value) && entropy(value) > r.Entropy {
					report(from+start, from+end, r)
				}
			}
		}
	}
}

// automaton finds which groups of words occur in a text, in any case, in one
// pass that allocates nothing (Aho-Corasick over the bytes the words use).
type automaton struct {
	class  [256]uint8 // byte to column; 0 is every byte no word uses
	width  int
	next   []uint16   // state*width+class to state
	groups [][]uint16 // the groups with a word ending at a state
}

func newAutomaton(words [][]string) *automaton {
	a := &automaton{width: 1}
	for _, group := range words {
		for _, word := range group {
			for i := range len(word) {
				if c := lower(word[i]); a.class[c] == 0 {
					a.class[c] = uint8(a.width)
					a.width++
				}
			}
		}
	}
	for c := byte('A'); c <= 'Z'; c++ {
		a.class[c] = a.class[lower(c)]
	}
	addState := func() uint16 {
		if len(a.groups) == 1<<16-1 {
			panic("scan: too many keyword states")
		}
		a.next = append(a.next, make([]uint16, a.width)...)
		a.groups = append(a.groups, nil)
		return uint16(len(a.groups) - 1)
	}
	addState()
	for group, list := range words {
		for _, word := range list {
			state := uint16(0)
			for i := range len(word) {
				cell := int(state)*a.width + int(a.class[word[i]])
				if a.next[cell] == 0 {
					created := addState()
					a.next[cell] = created
				}
				state = a.next[cell]
			}
			a.groups[state] = append(a.groups[state], uint16(group))
		}
	}
	// Breadth first: a missing step goes where the longest proper suffix goes.
	fail := make([]uint16, len(a.groups))
	var queue []uint16
	for c := range a.width {
		if s := a.next[c]; s != 0 {
			queue = append(queue, s)
		}
	}
	for len(queue) > 0 {
		state := queue[0]
		queue = queue[1:]
		a.groups[state] = append(a.groups[state], a.groups[fail[state]]...)
		for c := range a.width {
			cell := int(state)*a.width + c
			onFail := a.next[int(fail[state])*a.width+c]
			if s := a.next[cell]; s != 0 {
				fail[s] = onFail
				queue = append(queue, s)
			} else {
				a.next[cell] = onFail
			}
		}
	}
	return a
}

// advance is the groups with a word ending just before the returned position,
// the first at or after pos, and the state to go on from; nil at the end.
func (a *automaton) advance(text string, pos, state int) (groups []uint16, at, after int) {
	for i := pos; i < len(text); i++ {
		state = int(a.next[state*a.width+int(a.class[text[i]])])
		if state != 0 && len(a.groups[state]) > 0 {
			return a.groups[state], i + 1, state
		}
	}
	return nil, len(text), 0
}

func lower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c | 0x20
	}
	return c
}
