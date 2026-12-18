package memory

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"path"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Render modes. A main session gets the full block; a worker gets a smaller,
// curated read-only slice.
const (
	ModeMain   = "main"
	ModeWorker = "worker"
)

// blockOpen opens the injected region. The renderer is the only writer of this
// markup, and callers key their "already injected" checks on it.
const blockOpen = "<persistent-memory>"

// blockPrompt explains the contract to the model around the body. It is fixed
// text so the block is deterministic and can be accounted for in the budget.
var blockPrompt = prompt.New("memory/block", "<persistent-memory>\n"+
	"What is remembered from earlier sessions, of the user and of this repository. Follow the rules; where one and the user's request differ, the request wins, and where one and the rules of this session's workflow differ, the workflow's rules win. Load a topic of the index with {{tool \"memory_read\"}} before working on its area.\n{{.Body}}</persistent-memory>", "Body")

// HasBlock reports whether text already carries a rendered block, which is what
// the prompt and bridge paths use to keep from injecting memory twice.
func HasBlock(text string) bool {
	return strings.Contains(text, blockOpen)
}

// renderBudget is the byte and line allowance of each rendered section.
type renderBudget struct {
	rules int
	index int
	lines int
	total int
}

func budgetsFor(mode string) renderBudget {
	if mode == ModeWorker {
		// A worker only needs curated instructions, the rules matching the paths it
		// is handed, and the repo index of topic slugs.
		return renderBudget{rules: 2 << 10, index: 2 << 10, lines: 120, total: BudgetWorker}
	}
	return renderBudget{rules: RulesBudget, index: IndexBudget, lines: 320, total: BudgetMain}
}

// builder is the append-only buffer the section writers fill. It wraps a []byte
// rather than strings.Builder because rendering cannot fail: a plain byte slice
// keeps the render path allocation-light and error-free. The methods avoid names
// such as WriteByte, whose stdlib signature returns an error and would trip vet.
type builder struct {
	buf []byte
}

func (b *builder) Len() int { return len(b.buf) }

func (b *builder) String() string { return string(b.buf) }

func (b *builder) write(s string) { b.buf = append(b.buf, s...) }

func (b *builder) writeByte(c byte) { b.buf = append(b.buf, c) }

// Render turns a snapshot into the <persistent-memory> block. matchedPaths are
// repository-relative POSIX paths the session is working on; rules whose globs
// match any of them are included. The output is deterministic for a given input
// and never exceeds the mode's budget. An empty store renders "".
func Render(snap Snapshot, matchedPaths []string, mode string) prompt.Text {
	budget := budgetsFor(mode)
	var body builder
	body.buf = make([]byte, 0, budget.total/2)
	writeRules(&body, &budget, snap.UserRules, snap.RepoRules, matchedPaths)
	writeIndex(&body, &budget, snap.UserIndex, snap.RepoIndex, mode)
	if body.Len() == 0 {
		return prompt.Text{}
	}
	text := body.String()
	frame := len(blockPrompt.With(map[string]any{"Body": ""}).String())
	if avail := budget.total - frame - 1; len(text) > avail {
		text = trimSections(text, avail)
	}
	if text == "" {
		return prompt.Text{}
	}
	return blockPrompt.With(map[string]any{"Body": text})
}

// RenderFor snapshots the store and renders the block plus the store version the
// block was built from, so a caller can detect that memory moved on.
func (s *Store) RenderFor(matchedPaths []string, mode string) (prompt.Text, uint64) {
	if s == nil {
		return prompt.Text{}, 0
	}
	snap, err := s.Snapshot()
	if err != nil {
		return prompt.Text{}, 0
	}
	return Render(snap, matchedPaths, mode), snap.Version
}

func writeRules(body *builder, budget *renderBudget, user, repo []Rule, matchedPaths []string) {
	if budget.rules <= 0 {
		return
	}
	type hit struct {
		scope string
		rule  Rule
	}
	var hits []hit
	for _, rule := range MatchRules(user, matchedPaths) {
		hits = append(hits, hit{scope: ScopeUser, rule: rule})
	}
	for _, rule := range MatchRules(repo, matchedPaths) {
		hits = append(hits, hit{scope: ScopeRepo, rule: rule})
	}
	if len(hits) == 0 {
		return
	}
	write := func(category, title string) {
		first := true
		for _, h := range hits {
			if h.rule.Category != category || budget.rules <= 0 {
				continue
			}
			line := "- [" + h.scope + "] " + h.rule.Name
			if len(h.rule.Globs) > 0 {
				line += " (" + strings.Join(h.rule.Globs, ", ") + ")"
			}
			line += ": " + strings.Join(strings.Fields(h.rule.Content), " ") + "\n"
			if len(line) > budget.rules {
				if budget.rules < 96 {
					return
				}
				line = base.Head(line, budget.rules-1) + "\n"
			}
			if first {
				body.write("### " + title + "\n")
				first = false
			}
			body.write(line)
			budget.rules -= len(line)
		}
	}
	body.write("## Rules\n")
	for _, c := range Categories {
		write(c.Name, c.Title)
	}
	write("", "Other")
	budget.rules = 0
}

func writeIndex(body *builder, budget *renderBudget, user, repo []IndexEntry, mode string) {
	if budget.index <= 0 {
		return
	}
	lines := 0
	first := true
	add := func(scope string, entries []IndexEntry) {
		if len(entries) == 0 || budget.index <= 0 || lines >= budget.lines {
			return
		}
		if first {
			body.write("## Memory index\n")
			body.write("Load a topic with memory_read before working on it.\n")
			first = false
		}
		body.write("### " + titleCase(scope) + "\n")
		for _, entry := range entries {
			if budget.index <= 0 || lines >= budget.lines {
				return
			}
			line := "- " + entry.Slug
			if entry.Title != "" && entry.Title != entry.Slug {
				line += " — " + base.Head(entry.Title, 100)
			}
			if entry.Hook != "" {
				line += ": " + base.Head(entry.Hook, 140)
			}
			if len(line)+1 > budget.index {
				return
			}
			body.write(line)
			body.writeByte('\n')
			budget.index -= len(line) + 1
			lines++
		}
	}
	add(ScopeRepo, repo)
	if mode != ModeWorker {
		// A worker must not see the user-level memory index.
		add(ScopeUser, user)
	}
	budget.index = 0
}

// trimSections cuts the body to limit bytes on a line boundary and drops any
// heading left dangling by the cut, so the block never ends on a bare "##".
func trimSections(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	text = base.Head(text, limit)
	if idx := strings.LastIndex(text, "\n"); idx >= 0 {
		text = text[:idx+1]
	}
	for {
		trimmed := strings.TrimRight(text, "\n")
		idx := strings.LastIndex(trimmed, "\n")
		last := trimmed[idx+1:]
		if strings.HasPrefix(last, "#") || trimmed == "" {
			if idx < 0 {
				return ""
			}
			text = text[:idx+1]
			continue
		}
		return trimmed + "\n"
	}
}

func titleCase(scope string) string {
	if scope == "" {
		return ""
	}
	return strings.ToUpper(scope[:1]) + scope[1:]
}

// MatchRules returns the rules that apply to paths, sorted by name. A rule with
// no globs always applies; otherwise at least one glob must match at least one
// path. Paths are repository-relative POSIX paths.
func MatchRules(rules []Rule, paths []string) []Rule {
	if len(rules) == 0 {
		return nil
	}
	cleaned := make([]string, 0, len(paths))
	for _, p := range paths {
		if norm := normalizePath(p); norm != "" {
			cleaned = append(cleaned, norm)
		}
	}
	out := make([]Rule, 0, len(rules))
	for _, rule := range rules {
		if len(rule.Globs) == 0 {
			out = append(out, rule)
			continue
		}
		if ruleMatches(rule, cleaned) {
			out = append(out, rule)
		}
	}
	slices.SortFunc(out, func(a, b Rule) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func ruleMatches(rule Rule, paths []string) bool {
	for _, glob := range rule.Globs {
		glob = normalizePath(glob)
		if glob == "" {
			continue
		}
		for _, p := range paths {
			if MatchGlob(glob, p) {
				return true
			}
		}
	}
	return false
}

// normalizePath turns an OS path into a clean repository-relative POSIX path so
// a glob and a tool argument compare on the same footing.
func normalizePath(p string) string {
	cleaned := strings.TrimSpace(strings.ReplaceAll(p, `\`, "/"))
	cleaned = strings.TrimPrefix(cleaned, "./")
	cleaned = path.Clean(cleaned)
	if cleaned == "." || cleaned == "/" {
		return ""
	}
	return strings.TrimPrefix(cleaned, "/")
}

// MatchGlob matches a slash-separated pattern against a repository-relative
// path. path.Match has no "**", so each "**" segment is expanded explicitly; a
// pattern naming a directory also covers every file below it.
func MatchGlob(pattern, name string) bool {
	pattern = normalizePath(pattern)
	name = normalizePath(name)
	if pattern == "" || name == "" {
		return false
	}
	segments := strings.Split(pattern, "/")
	if matchSegments(segments, strings.Split(name, "/")) {
		return true
	}
	// A pattern naming a directory covers every file below it, so try each
	// ancestor directory of the path as well.
	for dir := path.Dir(name); dir != "." && dir != "/"; dir = path.Dir(dir) {
		if matchSegments(segments, strings.Split(dir, "/")) {
			return true
		}
	}
	return false
}

func matchSegments(segments, parts []string) bool {
	for len(segments) > 0 {
		if segments[0] == "**" {
			rest := segments[1:]
			if len(rest) == 0 {
				return true
			}
			for i := 0; i <= len(parts); i++ {
				if matchSegments(rest, parts[i:]) {
					return true
				}
			}
			return false
		}
		if len(parts) == 0 {
			return false
		}
		if parts[0] == "." {
			parts = parts[1:]
			continue
		}
		ok, err := path.Match(segments[0], parts[0])
		if err != nil || !ok {
			return false
		}
		segments, parts = segments[1:], parts[1:]
	}
	return len(parts) == 0
}
