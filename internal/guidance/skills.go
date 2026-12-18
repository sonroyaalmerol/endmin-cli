package guidance

import (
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
	depthMax := cmp.Or(r.depth, maxWalkDepth)
	var out []Skill
	walkErr := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return nil
		}
		depth := len(strings.Split(rel, string(filepath.Separator)))
		if entry.IsDir() {
			if rel != "." && (strings.HasPrefix(entry.Name(), ".") || depth == 1 && r.skip != "" && entry.Name() == r.skip || entry.Name() == "node_modules" || depth > depthMax || secretPartRe.MatchString(entry.Name())) {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Name() != skillFile {
			return nil
		}
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			return nil
		}
		if s, ok := readSkill(path); ok && (r.only == nil || slices.Contains(r.only, s.Name)) {
			s.FromRepo = r.fromRepo
			out = append(out, s)
		}
		return filepath.SkipDir // a skill's own folders hold no more skills
	})
	if r.depth > 0 {
		// A repository may keep copies of a skill deeper, for other agents;
		// the shallowest is its own.
		slices.SortStableFunc(out, func(a, b Skill) int {
			return cmp.Compare(strings.Count(a.Dir, string(filepath.Separator)), strings.Count(b.Dir, string(filepath.Separator)))
		})
	}
	if walkErr != nil {
		return out
	}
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
	front := frontMatter(string(data))
	description := front["description"]
	if description == "" {
		description = firstLine(body(string(data)))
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
func frontMatter(text string) map[string]string {
	out := map[string]string{}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return out
	}
	for i := 1; i < len(lines); i++ {
		line := lines[i]
		if strings.TrimSpace(line) == "---" {
			break
		}
		if line != strings.TrimLeft(line, " \t") {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if value == "" || value[0] == '>' || value[0] == '|' {
			var parts []string
			for i+1 < len(lines) && (lines[i+1] == "" || lines[i+1] != strings.TrimLeft(lines[i+1], " \t")) {
				i++
				if part := strings.TrimSpace(lines[i]); part != "" {
					parts = append(parts, part)
				}
			}
			value = strings.Join(parts, " ")
		}
		out[key] = unquote(value)
	}
	return out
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
func body(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return text
	}
	if _, after, found := strings.Cut(rest, "\n---"); found {
		_, after, _ = strings.Cut(after, "\n")
		return after
	}
	return text
}

// firstLine is the first line of text with words in it, as Claude Code
// takes for a skill without a description; unlike base.FirstLine it skips
// blank lines and trims each line.
func firstLine(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#")); line != "" {
			return line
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
