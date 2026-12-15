package workflow

import (
	"regexp"
	"strings"
)

const (
	KnowledgeKindFile = "file"
	KnowledgeKindSym  = "sym"
)

var (
	fileRefPattern = regexp.MustCompile(`[\w./-]+\.(?:[a-z][a-z0-9]{0,5})(?::\d+(?:-\d+)?)?`)
	tickPattern    = regexp.MustCompile("`([^`\n]+)`")
	symPattern     = regexp.MustCompile(`\b[A-Za-z_]\w*\.[A-Z]\w*`)
)

type KnowledgeEntity struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

func (e KnowledgeEntity) Key() string {
	return e.Kind + ":" + e.Name
}

func entityKey(kind, name string) string {
	return kind + ":" + name
}

func extractEntities(text string) map[string]int {
	out := make(map[string]int)
	add := func(kind, name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		out[entityKey(kind, name)]++
	}
	for _, match := range fileRefPattern.FindAllString(text, -1) {
		add(KnowledgeKindFile, fileRefName(match))
	}
	for _, match := range tickPattern.FindAllStringSubmatch(text, -1) {
		token := strings.TrimSpace(match[1])
		if token == "" || strings.ContainsAny(token, " \t") {
			continue
		}
		if fileRefPattern.MatchString(token) {
			add(KnowledgeKindFile, fileRefName(token))
			continue
		}
		if identifier(token) {
			add(KnowledgeKindSym, token)
		}
	}
	for _, match := range symPattern.FindAllString(text, -1) {
		add(KnowledgeKindSym, match)
	}
	return out
}

func fileRefName(match string) string {
	name := match
	if before, _, ok := strings.Cut(match, ":"); ok {
		name = before
	}
	name = strings.TrimPrefix(name, "./")
	return strings.TrimSpace(name)
}

func identifier(token string) bool {
	for _, r := range token {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_', r == '.', r == '/', r == '#', r == '-':
		default:
			return false
		}
	}
	return token != ""
}
