package guidance

import (
	"bytes"
	"cmp"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	maxSkills      = 200
	maxHeaderBytes = 16 << 10
	// maxDescRunes bounds description and when_to_use together, as Claude
	// Code does.
	maxDescRunes = 1536
	maxWalkDepth = 3
	// maxInstalledDepth reaches the skills of a whole repository, which
	// often sit deeper, such as in plugins/<name>/skills/<skill>.
	maxInstalledDepth = 5
	skillFile         = "SKILL.md"
	maxSkillFile      = 64 << 10
	maxSkillsInText   = 8 << 10
)

var secretPartRe = regexp.MustCompile(`(?i)^(?:secrets?|credentials?|private[-_]?keys?)(?:[._-]|$)`)

// Skill is one skill: a folder whose SKILL.md says, in its front matter,
// what the skill is for, and whose body and other files say how to do it.
type Skill struct {
	Name, Description string
	// Path is the skill's SKILL.md, and Dir its folder.
	Path, Dir string
	// FromRepo says the skill came with the repository, not from the user.
	FromRepo bool
	// ModelHidden keeps it from the models, which then never pick it
	// themselves (disable-model-invocation); the user can still run it.
	ModelHidden bool
	// UserHidden keeps it from the slash commands (user-invocable: false).
	UserHidden bool
	// Arguments name the positional arguments of a slash command, so the
	// body can use $name.
	Arguments []string

	// text is the body of a skill that comes with the harness, which has no
	// folder.
	text func() prompt.Text
}

// Builtin says whether the skill comes with the harness.
func (s Skill) Builtin() bool { return s.text != nil }

type root struct {
	dir      string
	fromRepo bool
	// skip names a folder right under dir that holds no skills for endmin.
	skip string
	// depth is how deep skills are looked for; zero is maxWalkDepth.
	depth int
	// only, when set, are the only skills of it that are used.
	only []string
}

// claudeSyncedDir is where the Claude apps sync their own skills into
// ~/.claude/skills. They drive tools only those apps have, such as their
// browser, desktop control and widgets.
const claudeSyncedDir = "synced"

// discover finds the skills under roots; the first root that has a skill
// of a name wins.
func discover(roots []root) []Skill {
	seen := map[string]bool{}
	var out []Skill
	for _, r := range roots {
		resolved, err := filepath.EvalSymlinks(r.dir)
		if err != nil {
			continue
		}
		for _, s := range discoverRoot(resolved, r) {
			if seen[s.Name] || len(out) == maxSkills {
				continue
			}
			seen[s.Name] = true
			s.FromRepo = r.fromRepo
			out = append(out, s)
		}
	}
	return out
}

// Discover finds the skills in one folder installed as a whole, such as a
// copy of a repository.
func Discover(dir string) []Skill {
	return discover([]root{{dir: dir, depth: maxInstalledDepth}})
}

func discoverRoot(dir string, r root) []Skill {
	if skills, ok := cachedRoot(dir, r); ok {
		return skills
	}
	depthMax := cmp.Or(r.depth, maxWalkDepth)
	var out []Skill
	var sigs []statSig
	cacheable := true
	walkErr := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			cacheable = false
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			cacheable = false
			return nil
		}
		depth := len(strings.Split(rel, string(filepath.Separator)))
		if entry.IsDir() {
			sigs = append(sigs, statOf(path))
			if rel != "." && (strings.HasPrefix(entry.Name(), ".") || depth == 1 && r.skip != "" && entry.Name() == r.skip || entry.Name() == "node_modules" || depth > depthMax || secretPartRe.MatchString(entry.Name())) {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Name() != skillFile {
			return nil
		}
		sigs = append(sigs, statOf(path))
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			return nil
		}
		if s, ok := readSkill(path); ok && (r.only == nil || slices.Contains(r.only, s.Name)) {
			out = append(out, s)
		}
		sigs = append(sigs, statOf(filepath.Join(filepath.Dir(path), "agents", "openai.yaml")))
		return filepath.SkipDir // a skill's own folders hold no more skills
	})
	if r.depth > 0 {
		// A repository may keep copies of a skill deeper, for other agents;
		// the shallowest is its own.
		slices.SortStableFunc(out, func(a, b Skill) int {
			return cmp.Compare(strings.Count(a.Dir, string(filepath.Separator)), strings.Count(b.Dir, string(filepath.Separator)))
		})
	}
	if walkErr != nil || !cacheable {
		return out
	}
	storeRoot(dir, r, out, sigs)
	return out
}

func readSkill(path string) (Skill, bool) {
	file, err := os.Open(path)
	if err != nil {
		return Skill{}, false
	}
	data, err := io.ReadAll(io.LimitReader(file, maxHeaderBytes))
	if closeErr := file.Close(); err != nil || closeErr != nil {
		return Skill{}, false
	}
	front := frontMatter(data)
	description := front["description"]
	if description == "" {
		description = firstLine(body(data))
	}
	s := Skill{
		Name:        front["name"],
		Description: clean(strings.TrimSpace(description + " " + front["when_to_use"])),
		Path:        path,
		Dir:         filepath.Dir(path),
		ModelHidden: isTrue(front["disable-model-invocation"]) || implicitOff(filepath.Dir(path)),
		UserHidden:  isFalse(front["user-invocable"]),
		Arguments:   argumentNames(front["arguments"]),
	}
	if s.Name == "" {
		s.Name = filepath.Base(s.Dir)
	}
	return s, s.Name != "" && !strings.ContainsAny(s.Name, " /\\\t")
}

// frontMatter reads the top-level keys of the YAML front matter, folding
// block scalars into one line. It is not a YAML parser: SKILL.md front
// matter holds plain keys, and the rest is not needed.
var (
	yamlFence     = []byte("---")
	yamlBodyClose = []byte("\n---")
)

func frontMatter(data []byte) map[string]string {
	out := map[string]string{}
	line, pos, ok := nextLine(data, 0)
	if !ok || !bytes.Equal(bytes.TrimSpace(line), yamlFence) {
		return out
	}
	for pos < len(data) {
		line, next, ok := nextLine(data, pos)
		if !ok {
			break
		}
		pos = next
		if bytes.Equal(bytes.TrimSpace(line), yamlFence) {
			break
		}
		if len(bytes.TrimLeft(line, " \t")) != len(line) {
			continue
		}
		key, value, ok := bytes.Cut(line, []byte(":"))
		if !ok {
			continue
		}
		key, value = bytes.TrimSpace(key), bytes.TrimSpace(value)
		if len(value) == 0 || value[0] == '>' || value[0] == '|' {
			var folded []byte
			for pos < len(data) {
				cont, next, ok := nextLine(data, pos)
				if !ok {
					break
				}
				if len(cont) != 0 && len(bytes.TrimLeft(cont, " \t")) == len(cont) {
					break
				}
				pos = next
				part := bytes.TrimSpace(cont)
				if len(part) == 0 {
					continue
				}
				if len(folded) > 0 {
					folded = append(folded, ' ')
				}
				folded = append(folded, part...)
			}
			value = folded
		}
		out[string(key)] = string(unquoteBytes(value))
	}
	return out
}

func nextLine(data []byte, pos int) ([]byte, int, bool) {
	if pos >= len(data) {
		return nil, pos, false
	}
	rest := data[pos:]
	line := rest
	next := len(data)
	if i := bytes.IndexByte(rest, '\n'); i >= 0 {
		line = rest[:i]
		next = pos + i + 1
	}
	if n := len(line); n > 0 && line[n-1] == '\r' {
		line = line[:n-1]
	}
	return line, next, true
}

func unquoteBytes(value []byte) []byte {
	if len(value) >= 2 && (value[0] == '"' && value[len(value)-1] == '"' || value[0] == '\'' && value[len(value)-1] == '\'') {
		return value[1 : len(value)-1]
	}
	return value
}

func isTrue(value string) bool {
	return slices.Contains([]string{"true", "yes", "on", "1"}, strings.ToLower(value))
}

func isFalse(value string) bool {
	return slices.Contains([]string{"false", "no", "off", "0"}, strings.ToLower(value))
}

// argumentNames reads arguments as a space-separated string or a YAML list,
// which frontMatter folds into "- a - b".
func argumentNames(value string) []string {
	var out []string
	for _, field := range strings.FieldsFunc(value, func(r rune) bool { return r == ' ' || r == ',' || r == '[' || r == ']' }) {
		if field = unquote(strings.TrimSpace(field)); field != "" && field != "-" {
			out = append(out, field)
		}
	}
	return out
}

var implicitOffRe = regexp.MustCompile(`(?m)^\s*allow_implicit_invocation:\s*false\s*$`)

// implicitOff reads Codex's agents/openai.yaml, whose
// policy.allow_implicit_invocation false keeps a skill from the models.
func implicitOff(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "agents", "openai.yaml"))
	return err == nil && len(data) < maxHeaderBytes && implicitOffRe.Match(data)
}

// body is what follows the front matter of a SKILL.md.
func body(data []byte) []byte {
	rest, ok := bytes.CutPrefix(data, []byte("---\n"))
	if !ok {
		rest, ok = bytes.CutPrefix(data, []byte("---\r\n"))
		if !ok {
			return data
		}
	}
	i := bytes.Index(rest, yamlBodyClose)
	if i < 0 {
		return data
	}
	tail := rest[i+len(yamlBodyClose):]
	j := bytes.IndexByte(tail, '\n')
	if j < 0 {
		return nil
	}
	return tail[j+1:]
}

// firstLine is the first line of text with words in it, as Claude Code
// takes for a skill without a description; unlike base.FirstLine it skips
// blank lines and trims each line.
func firstLine(data []byte) string {
	for pos := 0; pos < len(data); {
		line, next, ok := nextLine(data, pos)
		if !ok {
			break
		}
		pos = next
		if line = bytes.TrimSpace(bytes.TrimLeft(bytes.TrimSpace(line), "#")); len(line) > 0 {
			return string(line)
		}
	}
	return ""
}

func unquote(value string) string {
	if len(value) >= 2 && (value[0] == '"' && value[len(value)-1] == '"' || value[0] == '\'' && value[len(value)-1] == '\'') {
		return value[1 : len(value)-1]
	}
	return value
}

// clean flattens a description to one line of at most maxDescRunes runes.
func clean(text string) string {
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if runes := []rune(text); len(runes) > maxDescRunes {
		text = string(runes[:maxDescRunes])
	}
	return text
}
