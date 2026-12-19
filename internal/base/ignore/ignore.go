// Package ignore matches paths against .gitignore rules, as Git does.
package ignore

import (
	"bufio"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

type rule struct {
	base     string
	pattern  string
	negate   bool
	dirOnly  bool
	anchored bool
}

type Matcher struct {
	root     string
	exclude  []rule
	cache    map[string][]rule
	combined map[string][]rule
	dirs     map[string]bool
}

func New(root string) *Matcher {
	matcher := &Matcher{
		root:     root,
		cache:    make(map[string][]rule),
		combined: make(map[string][]rule),
		dirs:     make(map[string]bool),
	}
	if data, err := os.ReadFile(filepath.Join(root, ".git", "info", "exclude")); err == nil {
		matcher.exclude = parseRules(data, "")
	}
	return matcher
}

func (m *Matcher) Ignored(rel string, isDir bool) bool {
	rel = clean(rel)
	if rel == "" {
		return false
	}
	parts := strings.Split(rel, "/")
	if slices.Contains(parts, ".git") {
		return true
	}
	for i := 1; i < len(parts); i++ {
		ancestor := strings.Join(parts[:i], "/")
		if m.dirIgnored(ancestor) {
			return true
		}
	}
	return m.ignoredFor(rel, isDir)
}

func (m *Matcher) dirIgnored(rel string) bool {
	if ignored, ok := m.dirs[rel]; ok {
		return ignored
	}
	ignored := m.ignoredFor(rel, true)
	m.dirs[rel] = ignored
	return ignored
}

func (m *Matcher) ignoredFor(rel string, isDir bool) bool {
	dir := path.Dir(rel)
	if dir == "." {
		dir = ""
	}
	rules := m.rulesForDir(dir)
	ignored := false
	for _, item := range rules {
		if item.matches(rel, isDir) {
			ignored = !item.negate
		}
	}
	return ignored
}

func (m *Matcher) rulesForDir(dir string) []rule {
	if rules, ok := m.combined[dir]; ok {
		return rules
	}
	rules := make([]rule, 0, len(m.exclude)+8)
	rules = append(rules, m.exclude...)
	for _, current := range sourceDirs(dir) {
		rules = append(rules, m.rulesFor(current)...)
	}
	m.combined[dir] = rules
	return rules
}

func sourceDirs(dir string) []string {
	dirs := []string{""}
	if dir == "" {
		return dirs
	}
	parts := strings.Split(dir, "/")
	current := ""
	for _, part := range parts {
		if part == "" {
			continue
		}
		if current == "" {
			current = part
		} else {
			current += "/" + part
		}
		dirs = append(dirs, current)
	}
	return dirs
}

func (m *Matcher) rulesFor(dir string) []rule {
	if rules, ok := m.cache[dir]; ok {
		return rules
	}
	target := filepath.Join(m.root, filepath.FromSlash(dir), ".gitignore")
	data, err := os.ReadFile(target)
	if err != nil {
		m.cache[dir] = nil
		return nil
	}
	rules := parseRules(data, dir)
	m.cache[dir] = rules
	return rules
}

func Match(pattern, rel string) bool {
	item, ok := parseRule(pattern, "")
	if !ok {
		return false
	}
	item.negate = false
	return item.matches(clean(rel), true)
}

func clean(rel string) string {
	rel = filepath.ToSlash(rel)
	rel = strings.TrimPrefix(rel, "./")
	rel = strings.Trim(rel, "/")
	if rel == "." {
		return ""
	}
	return rel
}

func parseRules(data []byte, base string) []rule {
	rules := make([]rule, 0, 8)
	reader := bufio.NewReader(strings.NewReader(string(data)))
	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			if item, ok := parseRule(trimLine(line), base); ok {
				rules = append(rules, item)
			}
		}
		if err != nil {
			break
		}
	}
	return rules
}

func trimLine(line string) string {
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimSuffix(line, "\r")
	for len(line) > 0 && line[len(line)-1] == ' ' {
		backslashes := 0
		for i := len(line) - 2; i >= 0 && line[i] == '\\'; i-- {
			backslashes++
		}
		if backslashes%2 == 1 {
			break
		}
		line = line[:len(line)-1]
	}
	return line
}

func parseRule(line, base string) (rule, bool) {
	item := rule{base: base}
	if line == "" {
		return item, false
	}
	if strings.HasPrefix(line, `\#`) {
		line = line[1:]
	} else if strings.HasPrefix(line, "#") {
		return item, false
	}
	if strings.HasPrefix(line, `\!`) {
		line = line[1:]
	} else if strings.HasPrefix(line, "!") {
		item.negate = true
		line = line[1:]
	}
	if line == "" {
		return item, false
	}
	if strings.HasSuffix(line, "/") {
		item.dirOnly = true
		line = strings.TrimRight(line, "/")
	}
	if line == "" {
		return item, false
	}
	if strings.HasPrefix(line, "/") {
		item.anchored = true
		line = strings.TrimLeft(line, "/")
	}
	if line == "" {
		return item, false
	}
	if strings.Contains(line, "/") {
		item.anchored = true
	}
	item.pattern = line
	return item, true
}

func (r rule) matches(rel string, isDir bool) bool {
	rel = clean(rel)
	if rel == "" {
		return false
	}
	if r.base != "" {
		if rel == r.base || !strings.HasPrefix(rel, r.base+"/") {
			return false
		}
		rel = rel[len(r.base)+1:]
	}
	if rel == "" {
		return false
	}
	if !r.anchored {
		parts := strings.Split(rel, "/")
		for i, part := range parts {
			if matchSegment(r.pattern, part) {
				if !r.dirOnly || i < len(parts)-1 || isDir {
					return true
				}
			}
		}
		return false
	}
	parts := strings.Split(rel, "/")
	if matchGlob(r.pattern, rel) {
		if !r.dirOnly || isDir {
			return true
		}
	}
	for i := 1; i < len(parts); i++ {
		prefix := strings.Join(parts[:i], "/")
		if matchGlob(r.pattern, prefix) {
			return true
		}
	}
	return false
}

func matchGlob(pattern, rel string) bool {
	patternParts := strings.Split(pattern, "/")
	relParts := strings.Split(rel, "/")
	var walk func(int, int) bool
	walk = func(pi, ri int) bool {
		if pi == len(patternParts) {
			return ri == len(relParts)
		}
		part := patternParts[pi]
		if part == "**" {
			if pi == len(patternParts)-1 {
				return ri < len(relParts)
			}
			for i := ri; i <= len(relParts); i++ {
				if walk(pi+1, i) {
					return true
				}
			}
			return false
		}
		if ri >= len(relParts) {
			return false
		}
		if !matchSegment(part, relParts[ri]) {
			return false
		}
		return walk(pi+1, ri+1)
	}
	return walk(0, 0)
}

func matchSegment(pattern, segment string) bool {
	pattern = strings.ReplaceAll(pattern, "[!", "[^")
	matched, err := path.Match(pattern, segment)
	if err != nil {
		return false
	}
	return matched
}
