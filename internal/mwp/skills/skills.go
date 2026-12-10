package skills

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

const (
	maxSkills       = 200
	maxReadBytes    = 8 * 1024
	maxDescRunes    = 240
	lexicalMinScore = 2
	lexicalNameHit  = 6
	lexicalNameTok  = 2
	lexicalDescTok  = 1
	maxWalkDepth    = 3
)

var (
	secretPartRe = regexp.MustCompile(`(?i)^(?:secrets?|credentials?|private[-_]?keys?)(?:[._-]|$)`)
	stopwords    = map[string]bool{
		"the": true, "and": true, "for": true, "with": true, "that": true, "this": true,
		"from": true, "into": true, "your": true, "use": true, "when": true, "are": true,
		"was": true, "not": true, "but": true, "all": true, "any": true, "can": true,
		"has": true, "have": true, "its": true, "our": true, "out": true, "you": true,
		"will": true, "should": true, "before": true, "after": true, "then": true, "than": true,
		"them": true, "they": true, "their": true, "there": true, "these": true, "those": true,
		"what": true, "which": true, "while": true, "about": true, "over": true, "under": true,
		"only": true, "also": true, "more": true, "most": true, "some": true, "such": true,
		"very": true, "just": true, "like": true, "make": true, "made": true, "need": true,
		"needs": true, "does": true, "how": true,
	}
)

type Skill struct {
	Name        string
	Description string
	Path        string
	Dir         string
}

func Roots(piAgentDir, home, repoRoot string) []string {
	var candidates []string
	if piAgentDir != "" {
		candidates = append(candidates, filepath.Join(piAgentDir, "skills"))
	}
	if home != "" {
		candidates = append(candidates, filepath.Join(home, ".agents", "skills"))
	}
	if piAgentDir != "" {
		for _, pattern := range []string{
			filepath.Join(piAgentDir, "npm", "node_modules", "*", "skills"),
			filepath.Join(piAgentDir, "npm", "node_modules", "@*", "*", "skills"),
		} {
			matches, err := filepath.Glob(pattern)
			if err != nil {
				continue
			}
			candidates = append(candidates, matches...)
		}
	}
	if repoRoot != "" {
		candidates = append(candidates, filepath.Join(repoRoot, ".pi", "skills"))
		candidates = append(candidates, filepath.Join(repoRoot, ".agents", "skills"))
	}
	seen := make(map[string]bool, len(candidates))
	roots := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate == "" || seen[candidate] {
			continue
		}
		info, err := os.Stat(candidate)
		if err != nil || !info.IsDir() {
			continue
		}
		seen[candidate] = true
		roots = append(roots, candidate)
	}
	return roots
}

func Discover(roots []string) []Skill {
	seen := make(map[string]bool)
	out := make([]Skill, 0, 16)
	for _, root := range roots {
		if len(out) >= maxSkills {
			break
		}
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		for _, skill := range discoverRoot(resolved) {
			if seen[skill.Name] {
				continue
			}
			seen[skill.Name] = true
			out = append(out, skill)
			if len(out) >= maxSkills {
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func discoverRoot(root string) []Skill {
	var out []Skill
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		depth := 0
		if rel != "." {
			depth = len(strings.Split(rel, string(filepath.Separator)))
		}
		if entry.IsDir() {
			if entry.Name() == ".git" || entry.Name() == "node_modules" {
				return filepath.SkipDir
			}
			if depth > maxWalkDepth {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Name() != "SKILL.md" || depth > maxWalkDepth+1 {
			return nil
		}
		if secretPath(rel) {
			return nil
		}
		info, statErr := os.Lstat(path)
		if statErr != nil || !info.Mode().IsRegular() {
			return nil
		}
		skill, ok := readSkill(path)
		if !ok {
			return nil
		}
		out = append(out, skill)
		return nil
	}); err != nil {
		return out
	}
	return out
}

func readSkill(path string) (Skill, bool) {
	file, err := os.Open(path)
	if err != nil {
		return Skill{}, false
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			return
		}
	}()
	data, err := io.ReadAll(io.LimitReader(file, maxReadBytes))
	if err != nil {
		return Skill{}, false
	}
	name, description, disabled := parseFrontmatter(string(data))
	dir := filepath.Dir(path)
	if name == "" {
		name = filepath.Base(dir)
	}
	if name == "" || disabled {
		return Skill{}, false
	}
	return Skill{Name: name, Description: sanitize(description), Path: path, Dir: dir}, true
}

func parseFrontmatter(text string) (string, string, bool) {
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return "", "", false
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return "", "", false
	}
	var name, description string
	var disabled bool
	for i := 1; i < end; i++ {
		line := lines[i]
		if line != strings.TrimLeft(line, " \t") {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		switch key {
		case "name":
			name = unquote(value)
		case "description":
			if strings.HasPrefix(value, ">") || strings.HasPrefix(value, "|") {
				var parts []string
				j := i + 1
				for ; j < end; j++ {
					next := lines[j]
					if strings.TrimSpace(next) == "" {
						continue
					}
					if next == strings.TrimLeft(next, " \t") {
						break
					}
					parts = append(parts, strings.TrimSpace(next))
				}
				description = strings.Join(parts, " ")
				i = j - 1
				continue
			}
			description = unquote(value)
		case "disable-model-invocation":
			disabled = strings.EqualFold(value, "true")
		}
	}
	return name, description, disabled
}

func unquote(value string) string {
	if len(value) >= 2 {
		if value[0] == '"' && value[len(value)-1] == '"' {
			return value[1 : len(value)-1]
		}
		if value[0] == '\'' && value[len(value)-1] == '\'' {
			return value[1 : len(value)-1]
		}
	}
	return value
}

func sanitize(text string) string {
	cleaned := make([]rune, 0, len(text))
	for _, r := range text {
		if r == '\n' || r == '\r' || r == '\t' || unicode.IsControl(r) {
			cleaned = append(cleaned, ' ')
			continue
		}
		cleaned = append(cleaned, r)
	}
	out := strings.Join(strings.Fields(string(cleaned)), " ")
	runes := []rune(out)
	if len(runes) > maxDescRunes {
		out = string(runes[:maxDescRunes])
	}
	return out
}

func secretPath(rel string) bool {
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part != "" && secretPartRe.MatchString(part) {
			return true
		}
	}
	return false
}

func Lexical(prompt string, all []Skill, n int) []Skill {
	if n <= 0 || len(all) == 0 {
		return nil
	}
	promptSet := make(map[string]bool)
	for _, token := range tokens(prompt) {
		promptSet[token] = true
	}
	lowerPrompt := strings.ToLower(prompt)
	type scored struct {
		skill Skill
		score int
	}
	var hits []scored
	for _, skill := range all {
		score := 0
		name := strings.ToLower(skill.Name)
		for _, variant := range []string{name, strings.NewReplacer("-", " ", "_", " ").Replace(name)} {
			if variant != "" && strings.Contains(lowerPrompt, variant) {
				score += lexicalNameHit
				break
			}
		}
		for _, token := range tokens(name) {
			if promptSet[token] {
				score += lexicalNameTok
			}
		}
		seen := make(map[string]bool)
		for _, token := range tokens(skill.Description) {
			if seen[token] {
				continue
			}
			seen[token] = true
			if promptSet[token] {
				score += lexicalDescTok
			}
		}
		if score < lexicalMinScore {
			continue
		}
		hits = append(hits, scored{skill: skill, score: score})
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].skill.Name < hits[j].skill.Name
	})
	if len(hits) > n {
		hits = hits[:n]
	}
	out := make([]Skill, len(hits))
	for i, hit := range hits {
		out[i] = hit.skill
	}
	return out
}

func tokens(text string) []string {
	var out []string
	var b []byte
	flush := func() {
		if len(b) == 0 {
			return
		}
		token := strings.ToLower(string(b))
		b = b[:0]
		if len(token) < 3 || stopwords[token] {
			return
		}
		out = append(out, token)
	}
	for _, r := range text {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			b = append(b, byte(unicode.ToLower(r)))
			continue
		}
		flush()
	}
	flush()
	return out
}

type Access int

const (
	AccessRead Access = iota
	AccessScoutTool
)

func Block(list []Skill, access Access) string {
	if len(list) == 0 {
		return ""
	}
	lines := []string{BlockHeader, accessNote(access, true)}
	for _, skill := range list {
		if skill.Description == "" {
			lines = append(lines, fmt.Sprintf(BlockEntryNoDescFmt, skill.Name, skill.Path))
			continue
		}
		lines = append(lines, fmt.Sprintf(BlockEntryFmt, skill.Name, skill.Description, skill.Path))
	}
	return strings.Join(lines, "\n")
}

func BlockIndex(list []Skill, access Access) string {
	if len(list) == 0 {
		return ""
	}
	note := accessNote(access, false)
	parts := []string{IndexHeader, "\n", note}
	size := len(IndexHeader) + 1 + len(note)
	for _, skill := range list {
		entry := fmt.Sprintf(IndexEntryFmt, skill.Name, skill.Path)
		if size+1+len(entry) > IndexCap {
			break
		}
		parts = append(parts, "\n", entry)
		size += 1 + len(entry)
	}
	return strings.Join(parts, "")
}

func accessNote(access Access, block bool) string {
	if access == AccessScoutTool {
		if block {
			return BlockScoutEntry
		}
		return IndexScoutEntry
	}
	if block {
		return BlockReadEntry
	}
	return IndexReadEntry
}
