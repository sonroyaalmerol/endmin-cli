package worker

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/skills"
	"github.com/sonroyaalmerol/endmin-cli/internal/pathfilter"
)

const (
	skillRootsEnv     = "ENDMIN_SKILL_ROOTS"
	skillAllowlistEnv = "ENDMIN_SKILLS"
	skillAgentDirEnv  = "ENDMIN_DIR"
	defaultSkillFile  = "SKILL.md"
	skillReadLimit    = 8192
	skillFileLimit    = 1 << 20
)

var skillExtensions = map[string]bool{".md": true, ".txt": true}

type SkillSource interface {
	SkillRoots() []string
	SkillAllowlist() []string
}

func ScoutSkill(name, path string, line, limit int) (string, error) {
	return ScoutSkillWith(nil, name, path, line, limit)
}

func ScoutSkillWith(source SkillSource, name, path string, line, limit int) (string, error) {
	roots, allowlist := scoutSkillConfig(source)
	found, ok := findSkill(skills.Discover(roots), name)
	if !ok || !skillAllowed(allowlist, name) {
		return "", errors.New(ErrScoutSkillName)
	}
	if path == "" {
		path = defaultSkillFile
	}
	if !validSkillPath(path) {
		return "", errors.New(ErrScoutSkillPath)
	}
	if line <= 0 {
		line = 1
	}
	if limit <= 0 {
		limit = 60
	}
	target, ok := resolveSkillFile(found.Dir, path)
	if !ok {
		return "", errors.New(ErrScoutSkillPath)
	}
	data, err := readSkillFile(target)
	if err != nil {
		return "", errors.New(ErrScoutSkillPath)
	}
	lines := strings.Split(string(data), "\n")
	start := line - 1
	end := start + limit
	if start > len(lines) {
		start = len(lines)
	}
	if end > len(lines) {
		end = len(lines)
	}
	label := name + "/" + path
	excerpt := make([]string, 0, end-start)
	for i, text := range lines[start:end] {
		excerpt = append(excerpt, fmt.Sprintf("%s:%d: %s", label, line+i, text))
	}
	content := TruncateHead(strings.Join(excerpt, "\n"), skillReadLimit).Content
	if content == "" {
		return NoLinesInRange, nil
	}
	return content, nil
}

func scoutSkillConfig(source SkillSource) ([]string, []string) {
	if source == nil {
		return scoutSkillRoots(), nil
	}
	return source.SkillRoots(), source.SkillAllowlist()
}

func scoutSkillRoots() []string {
	if raw := os.Getenv(skillRootsEnv); raw != "" {
		var roots []string
		for _, root := range filepath.SplitList(raw) {
			if root != "" {
				roots = append(roots, root)
			}
		}
		return roots
	}
	agentDir := os.Getenv(skillAgentDirEnv)
	home := ""
	if h, err := os.UserHomeDir(); err == nil {
		home = h
	}
	if agentDir == "" && home != "" {
		agentDir = filepath.Join(home, ".endmin-cli")
	}
	cwd := ""
	if wd, err := os.Getwd(); err == nil {
		cwd = wd
	}
	return skills.Roots(agentDir, home, cwd)
}

func readSkillFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			return
		}
	}()
	return io.ReadAll(io.LimitReader(file, skillFileLimit))
}

func findSkill(all []skills.Skill, name string) (skills.Skill, bool) {
	for _, skill := range all {
		if skill.Name == name {
			return skill, true
		}
	}
	return skills.Skill{}, false
}

func skillAllowed(allowlist []string, name string) bool {
	if allowlist != nil {
		return slices.Contains(allowlist, name)
	}
	raw := os.Getenv(skillAllowlistEnv)
	if raw == "" {
		return true
	}
	for allowed := range strings.SplitSeq(raw, ",") {
		if strings.TrimSpace(allowed) == name {
			return true
		}
	}
	return false
}

func validSkillPath(path string) bool {
	if path == "" || strings.HasPrefix(path, "/") || filepath.IsAbs(path) || !skillExtensions[filepath.Ext(path)] {
		return false
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == "" || pathfilter.SkipPart(part) {
			return false
		}
	}
	return true
}

func resolveSkillFile(dir, path string) (string, bool) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", false
	}
	target, err := filepath.EvalSymlinks(filepath.Join(dir, filepath.FromSlash(path)))
	if err != nil || !withinRoot(root, target) {
		return "", false
	}
	info, err := os.Lstat(target)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return target, true
}

// withinRoot reports whether target is a strict descendant of root. It compares
// with filepath.Rel instead of a string prefix so the check works where the
// separator or the case of the two paths differs, as on Windows.
func withinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || filepath.IsAbs(rel) {
		return false
	}
	if runtime.GOOS == "windows" {
		rel = strings.ToLower(rel)
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
