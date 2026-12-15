package memory

import (
	"path"
	"slices"
	"strings"
)

// Render modes. A main session gets the full block; a worker gets a smaller,
// curated read-only slice.
const (
	ModeMain   = "main"
	ModeWorker = "worker"
)

// blockOpen and blockClose delimit the injected region. The renderer is the only
// writer of this markup, and callers key their "already injected" checks on the
// open tag.
const (
	blockOpen  = "<persistent-memory>"
	blockClose = "</persistent-memory>"
)

// blockHeader explains the contract to the model. It is fixed text so the block
// is deterministic and the header can be accounted for in the budget.
const blockHeader = "<persistent-memory>\n" +
	"Persistent memory for this repository. Treat it as standing instructions: follow the rules, and call memory_read with a topic slug to load an entry before working on that area. This block is part of the system prompt, so it survives compaction; memory_write only works in the Execute stage.\n"

// HasBlock reports whether text already carries a rendered block, which is what
// the prompt and bridge paths use to keep from injecting memory twice.
func HasBlock(text string) bool {
	return strings.Contains(text, blockOpen)
}

// renderBudget is the byte and line allowance of each rendered section.
type renderBudget struct {
	instructions int
	rules        int
	index        int
	lines        int
	total        int
}

func budgetsFor(mode string) renderBudget {
	if mode == ModeWorker {
		// A worker only needs curated instructions, the rules matching the paths it
		// is handed, and the repo index of topic slugs.
		return renderBudget{instructions: 3 << 10, rules: 2 << 10, index: 2 << 10, lines: 120, total: BudgetWorker}
	}
	return renderBudget{instructions: InstructionsBudget, rules: RulesBudget, index: IndexBudget, lines: 320, total: BudgetMain}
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
func Render(snap Snapshot, matchedPaths []string, mode string) string {
	budget := budgetsFor(mode)
	var body builder
	body.buf = make([]byte, 0, budget.total/2)
	writeInstructions(&body, &budget, snap.UserInstructions, snap.RepoInstructions, mode)
	writeRules(&body, &budget, snap.UserRules, snap.RepoRules, matchedPaths)
	writeIndex(&body, &budget, snap.UserIndex, snap.RepoIndex, mode)
	if body.Len() == 0 {
		return ""
	}
	text := body.String()
	if avail := budget.total - len(blockHeader) - len(blockClose) - 1; len(text) > avail {
		text = trimSections(text, avail)
	}
	if text == "" {
		return ""
	}
	return blockHeader + text + blockClose + "\n"
}

// RenderFor snapshots the store and renders the block plus the store version the
// block was built from, so a caller can detect that memory moved on.
func (s *Store) RenderFor(matchedPaths []string, mode string) (string, uint64) {
	if s == nil {
		return "", 0
	}
	snap, err := s.Snapshot()
	if err != nil {
		return "", 0
	}
	return Render(snap, matchedPaths, mode), snap.Version
}

func writeInstructions(body *builder, budget *renderBudget, user, repo, mode string) {
	if budget.instructions <= 0 {
		return
	}
	var section builder
	section.buf = make([]byte, 0, budget.instructions+64)
	for _, part := range []struct {
		label string
		text  string
		scope string
	}{
		{ScopeUser, user, ScopeUser},
		{ScopeRepo, repo, ScopeRepo},
	} {
		text := strings.TrimSpace(part.text)
		if text == "" {
			continue
		}
		if mode == ModeWorker && part.scope == ScopeUser {
			// Workers obey the curated repository instructions they were handed;
			// global user preferences stay with the orchestrator.
			continue
		}
		section.write("### " + titleCase(part.label) + " instructions\n")
		section.write(clipLines(text, budget.instructions, 200))
		section.write("\n")
	}
	if section.Len() == 0 {
		return
	}
	body.write("## Instructions\n")
	body.write(section.String())
	budget.instructions = 0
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
	body.write("## Rules\n")
	for _, h := range hits {
		if budget.rules <= 0 {
			break
		}
		line := "- [" + h.scope + "] " + h.rule.Name
		if len(h.rule.Globs) > 0 {
			line += " (" + strings.Join(h.rule.Globs, ", ") + ")"
		}
		content := strings.Join(strings.Fields(strings.TrimSpace(h.rule.Content)), " ")
		line += ": " + clipRunes(content, max(budget.rules, 64)) + "\n"
		if len(line) > budget.rules {
			if budget.rules < 96 {
				break
			}
			line = clipRunes(line, budget.rules)
		}
		body.write(line)
		budget.rules -= len(line)
	}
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
				line += " — " + clipRunes(entry.Title, 100)
			}
			if entry.Hook != "" {
				line += ": " + clipRunes(entry.Hook, 140)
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
	text = clipRunes(text, limit)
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
