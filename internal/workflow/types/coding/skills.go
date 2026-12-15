package coding

import (
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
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

func ScoutSkillWith(source SkillSource, name, path string, line, limit int) (string, error) {
	roots, allowlist := scoutSkillConfig(source)
	found, ok := findSkill(spec.SkillDiscover(roots), name)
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
	return spec.SkillRoots(agentDir, home, cwd)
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

func findSkill(all []spec.Skill, name string) (spec.Skill, bool) {
	for _, skill := range all {
		if skill.Name == name {
			return skill, true
		}
	}
	return spec.Skill{}, false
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
		if part == "" || base.SkipPathPart(part) {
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

func (d Deps) selectSkills(prompt, cwd string) (spec.SkillSelection, []string) {
	cfg := d.Config.Models
	if cfg.SkillsConfig().Mode == spec.SkillsOff {
		return spec.SkillSelection{Source: spec.SkillSourceOff}, nil
	}
	roots := d.skillRoots(cwd)
	all := spec.SkillDiscover(roots)
	return spec.SkillSelect(prompt, all, cfg.SkillsConfig()), roots
}

func (d Deps) skillRoots(cwd string) []string {
	if d.Config.Skills != nil {
		return d.Config.Skills.SkillRoots()
	}
	home := ""
	if h, err := os.UserHomeDir(); err == nil {
		home = h
	}
	return spec.SkillRoots(d.Store.AgentDir, home, repoRoot(cwd))
}

func repoRoot(cwd string) string {
	dir := cwd
	for dir != "" {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return cwd
}

func skillText(sel spec.SkillSelection, access spec.SkillAccess) string {
	if len(sel.Skills) == 0 {
		return ""
	}
	if sel.Full {
		return SkillBlockPrefix + spec.SkillBlockIndex(sel.Skills, access)
	}
	return SkillBlockPrefix + spec.SkillBlock(sel.Skills, access)
}

// skillNotes is skillNote as the first lines of a worker's log.
func skillNotes(sel spec.SkillSelection) []string {
	if note := skillNote(sel); note != "" {
		return []string{note}
	}
	return nil
}

func skillNote(sel spec.SkillSelection) string {
	if len(sel.Skills) == 0 {
		return ""
	}
	if sel.Full {
		return fmt.Sprintf(SkillFullNoteFmt, len(sel.Skills), sel.Source)
	}
	names := make([]string, 0, len(sel.Skills))
	for _, skill := range sel.Skills {
		names = append(names, skill.Name)
	}
	return fmt.Sprintf(SkillNoteFmt, strings.Join(names, ", "), sel.Source)
}
