// Package guidance is what the user wants every model to know beyond the
// harness's own prompts: their standing instructions, for everyone or for one
// workflow type or role, the repository's AGENTS.md, and the skills installed
// for the user and in the repository. A Guide renders it for one audience and
// gives the one tool to read a skill, so the primary model of every workflow
// and every worker get the same guidance the same way.
//
// What a repository brings itself, its AGENTS.md and skills, is text
// someone else wrote; it reaches the models only once the user said the
// repository may give them instructions.
package guidance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// ReadSkillName is the tool that reads a skill.
const ReadSkillName = toolloop.ReadSkillName

const maxRepoInstructions = 16 << 10

// Config is where a Guide finds things.
type Config struct {
	// Store holds the user's instructions and their answer about the
	// repository; nil has neither.
	Store *memory.Store
	// AgentDir, Home and RepoRoot are where skills are looked for; Cwd is
	// where the session works, whose AGENTS.md files count up to RepoRoot.
	AgentDir, Home, RepoRoot, Cwd string
	// Roots, when set, are the only folders skills are looked for in.
	Roots []string
	// Allow, when set, are the only skills that may be used.
	Allow []string
	// Selection, when set, is asked for Roots and Allow on every use instead,
	// so a change in the settings applies to a guide already made.
	Selection func() (roots, allow []string)
	// Installed, when set, gives the folders of skills the user installed
	// from elsewhere, such as GitHub, on every use. They are looked in after
	// the others, also when Roots are set.
	Installed func() []Folder
}

// Folder is a folder of skills installed as a whole.
type Folder struct {
	Dir string
	// Only, when set, are the only skills of it that are used.
	Only []string
}

// Audience is who guidance is rendered for.
type Audience struct {
	// Workflow is the workflow type's name, such as coding or ops.
	Workflow string
	// Role is the model's role, such as primary or technician-linux.
	Role spec.Role
	// Task helps surface relevant skills without loading their instructions.
	Task string
}

// Guide renders guidance. It reads what it needs each time, so an
// instruction the user changes reaches the next session and worker.
type Guide struct{ cfg Config }

// New makes a Guide.
func New(cfg Config) *Guide { return &Guide{cfg: cfg} }

// selection is the folders and skills the settings choose now.
func (g *Guide) selection() ([]string, []string) {
	if g.cfg.Selection != nil {
		return g.cfg.Selection()
	}
	return g.cfg.Roots, g.cfg.Allow
}

// Trust says whether the repository may give the models instructions, and
// whether the user was asked.
func (g *Guide) Trust() (trusted, decided bool) {
	if g == nil || g.cfg.Store == nil {
		return false, false
	}
	trusted, decided, err := g.cfg.Store.RepoTrust()
	return trusted && err == nil, decided && err == nil
}

// SetTrust keeps the user's answer about the repository.
func (g *Guide) SetTrust(trusted bool) error {
	if g == nil || g.cfg.Store == nil {
		return errors.New("guidance: no memory store to keep the answer in")
	}
	return g.cfg.Store.SetRepoTrust(trusted)
}

// RepoBrings lists what the repository itself would give the models: its
// AGENTS.md files and skills. Empty when there is nothing to ask about.
func (g *Guide) RepoBrings() []string {
	if g == nil || g.cfg.RepoRoot == "" {
		return nil
	}
	var out []string
	for _, file := range g.agentFiles() {
		out = append(out, g.rel(file))
	}
	for _, s := range discover(g.repoRoots()) {
		out = append(out, "skill "+s.Name)
	}
	return out
}

func (g *Guide) rel(path string) string {
	if rel, err := filepath.Rel(g.cfg.RepoRoot, path); err == nil {
		return filepath.ToSlash(rel)
	}
	return path
}

func (g *Guide) repoRoots() []root {
	if roots, _ := g.selection(); g.cfg.RepoRoot == "" || len(roots) > 0 {
		return nil
	}
	// As Claude Code and Codex do, every folder from where the session works
	// up to the root brings its skills, the nearest first.
	var out []root
	dir := g.cfg.Cwd
	if dir == "" || !fspath.Within(g.cfg.RepoRoot, dir) {
		dir = g.cfg.RepoRoot
	}
	for {
		out = append(out, root{dir: filepath.Join(dir, ".agents", "skills"), fromRepo: true}, root{dir: filepath.Join(dir, ".claude", "skills"), fromRepo: true})
		if dir == g.cfg.RepoRoot {
			return out
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return out
		}
		dir = parent
	}
}

// roots are where skills are looked for: the repository's first, when it is
// trusted, as it knows its own work best; then the user's, and last what the
// user installed, so a skill of their own wins over one of the same name.
func (g *Guide) roots() []root {
	return append(g.localRoots(), g.installedRoots()...)
}

func (g *Guide) installedRoots() []root {
	if g.cfg.Installed == nil {
		return nil
	}
	var out []root
	for _, f := range g.cfg.Installed() {
		out = append(out, root{dir: f.Dir, depth: maxInstalledDepth, only: f.Only})
	}
	return out
}

func (g *Guide) localRoots() []root {
	if roots, _ := g.selection(); len(roots) > 0 {
		out := make([]root, len(roots))
		for i, dir := range roots {
			out[i] = root{dir: dir}
		}
		return out
	}
	var out []root
	if trusted, _ := g.Trust(); trusted {
		out = append(out, g.repoRoots()...)
	}
	if g.cfg.AgentDir != "" {
		out = append(out, root{dir: filepath.Join(g.cfg.AgentDir, "skills")})
	}
	if g.cfg.Home != "" {
		out = append(out, root{dir: filepath.Join(g.cfg.Home, ".agents", "skills")}, root{dir: filepath.Join(g.cfg.Home, ".claude", "skills"), skip: claudeSyncedDir})
	}
	return out
}

// Skills are the skills that may be used.
func (g *Guide) Skills() []Skill {
	if g == nil {
		return nil
	}
	all := withBuiltins(discover(g.roots()))
	if _, allow := g.selection(); allow != nil {
		all = slices.DeleteFunc(slices.Clone(all), func(s Skill) bool { return !slices.Contains(allow, s.Name) })
	}
	return all
}

// Skill is the skill named name, if it may be used.
func (g *Guide) Skill(name string) (Skill, bool) {
	for _, s := range g.Skills() {
		if s.Name == name {
			return s, true
		}
	}
	return Skill{}, false
}

const catalogKey = "Catalog"

var (
	instructionsPrompt   = prompt.New("guidance/instructions", "<instructions>\nThe user's standing instructions. Follow them, unless they conflict with the rules of this {{.Of}}, which win.\n{{.Instructions}}</instructions>", "Of", "Instructions")
	skillsPrompt         = prompt.New("guidance/skills", "<skills>\nCheck this list before starting and when the work changes. Use {{tool \"read_skill\"}} once per relevant skill and apply its instructions. Read supporting files with path and resolve scripts against the skill directory. When delegating, pass along relevant skill names.\n{{.Catalog}}</skills>", catalogKey)
	agentSkillsPrompt    = prompt.New("guidance/agent-skills", "<skills>\nCheck this list before starting and when the work changes. For each relevant skill, read its {{lit \"SKILL.md\"}}, at the path given, before you start, and follow it. When a skill references relative paths, resolve them against the skill's directory (the parent of {{lit \"SKILL.md\"}}) and use absolute paths in tool calls.\n{{.Catalog}}</skills>", catalogKey)
	readSkillDescription = prompt.New("guidance/read_skill", `Read a skill listed under <skills>: its SKILL.md, or with path another file of the skill's folder that SKILL.md points to.`)
)

// Text is the guidance for audience, to follow a system prompt; empty when
// there is none.
func (g *Guide) Text(audience Audience) prompt.Text {
	return g.text(audience, "workflow", false)
}

// AgentText is Text for an agent that reads files with tools of its own,
// which is given the path of each skill instead of read_skill.
func (g *Guide) AgentText(audience Audience) prompt.Text {
	return g.text(audience, "task", true)
}

func (g *Guide) text(audience Audience, of string, paths bool) prompt.Text {
	if g == nil {
		return prompt.Text{}
	}
	var out prompt.Text
	if instructions := g.instructions(audience); instructions != "" {
		out = prompt.Join(out, instructionsPrompt.With(map[string]any{"Of": of, "Instructions": instructions}))
	}
	visible := g.visible(paths)
	if catalog := catalog(visible, paths); catalog != "" {
		skills := skillsPrompt
		if paths {
			skills = agentSkillsPrompt
		}
		out = prompt.Join(out, skills.With(map[string]any{catalogKey: catalog}), matches(audience.Task, visible, nil))
	}
	return out
}

func (g *Guide) instructions(audience Audience) string {
	var out base.TextBuffer
	if g.cfg.Store != nil {
		for _, scope := range []struct{ name, title string }{{memory.ScopeUser, "From the user"}, {memory.ScopeRepo, "From the user, for this repository"}} {
			all, err := g.cfg.Store.AllInstructions(scope.name)
			if err != nil {
				continue
			}
			for _, key := range audienceKeys(all, audience) {
				if text := strings.TrimSpace(all[key]); text != "" {
					out.Add("## ", scope.title, label(key), "\n", text, "\n")
				}
			}
		}
	}
	if trusted, _ := g.Trust(); trusted {
		size := 0
		for _, file := range g.agentFiles() {
			data, err := os.ReadFile(file)
			if err != nil {
				continue
			}
			text := strings.TrimSpace(borrow.View(data))
			if text == "" {
				continue
			}
			if size+len(text) > maxRepoInstructions {
				text = text[:max(maxRepoInstructions-size, 0)] + cutShort
			}
			size += len(text)
			out.Add("## ", g.rel(file), ", from the repository\n", text, "\n")
			if size >= maxRepoInstructions {
				break
			}
		}
	}
	return out.String()
}

// audienceKeys are the stored audiences that apply, everyone's first. A role
// addition also covers the role's specialists: technician covers
// technician-linux.
func audienceKeys(all map[string]string, audience Audience) []string {
	keys := []string{""}
	if audience.Workflow != "" {
		keys = append(keys, memory.AudienceWorkflow+audience.Workflow)
	}
	role := string(audience.Role)
	var roles []string
	for key := range all {
		if name, ok := strings.CutPrefix(key, memory.AudienceRole); ok && role != "" && (name == role || strings.HasPrefix(role, name+"-") || retiredLead(name, audience.Role)) {
			roles = append(roles, key)
		}
	}
	slices.Sort(roles)
	return append(keys, roles...)
}

func label(key string) string {
	switch {
	case key == "":
		return ""
	case strings.HasPrefix(key, memory.AudienceWorkflow):
		return ", for the " + strings.TrimPrefix(key, memory.AudienceWorkflow) + " workflow"
	default:
		return ", for the " + strings.TrimPrefix(key, memory.AudienceRole) + " role"
	}
}

// agentFiles are the AGENTS.md files from the repository's root down to the
// working directory, or CLAUDE.md where a folder has no AGENTS.md.
func (g *Guide) agentFiles() []string {
	if g.cfg.RepoRoot == "" {
		return nil
	}
	dirs := []string{g.cfg.RepoRoot}
	if rel, err := filepath.Rel(g.cfg.RepoRoot, g.cfg.Cwd); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		dir := g.cfg.RepoRoot
		for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
			dir = filepath.Join(dir, part)
			dirs = append(dirs, dir)
		}
	}
	var out []string
	for _, dir := range dirs {
		for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
			file := filepath.Join(dir, name)
			if info, err := os.Lstat(file); err == nil && info.Mode().IsRegular() {
				out = append(out, file)
				break
			}
		}
	}
	return out
}

func (g *Guide) visible(paths bool) []Skill {
	var visible []Skill
	for _, s := range g.Skills() {
		if !s.ModelHidden && !(paths && s.Builtin()) {
			visible = append(visible, s)
		}
	}
	return visible
}

// catalog shortens descriptions evenly when they would not all fit.
func catalog(visible []Skill, paths bool) string {
	if len(visible) == 0 {
		return ""
	}
	limit := maxDescRunes
	for {
		size := 0
		for _, s := range visible {
			size += len(s.Name) + 4 + min(len(s.Description), limit)
		}
		if size <= maxSkillsInText || limit <= 80 {
			break
		}
		limit = limit * 3 / 4
	}
	var out base.TextBuffer
	for _, s := range visible {
		desc := s.Description
		if runes := []rune(desc); len(runes) > limit {
			desc = string(runes[:limit]) + "…"
		}
		out.Add("- ", s.Name, ": ", desc)
		if paths {
			out.Add(" (", s.Path, ")")
		}
		out.Add("\n")
	}
	return out.String()
}

// Tool reads a skill: its SKILL.md, or another file of its folder.
func (g *Guide) Tool() toolloop.Tool {
	return toolloop.Tool{
		ToolSpec: llm.ToolSpec{
			Name:        ReadSkillName,
			Description: readSkillDescription.Text().String(),
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["name"],"properties":{` +
				`"name":{"type":"string","description":"The skill's name"},` +
				`"path":{"type":"string","description":"A file of the skill's folder, relative to it; default SKILL.md"}}}`),
		},
		Parallel: true,

		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in toolloop.ReadSkillArgs
			if err := toolloop.DecodeArgs(args, &in); err != nil {
				return "", err
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}
			return g.Read(in.Name, in.Path)
		},
	}
}

// Read returns a file of a skill's folder, SKILL.md by default.
func (g *Guide) Read(name, path string) (string, error) {
	s, ok := g.Skill(strings.TrimSpace(name))
	if !ok {
		return "", fmt.Errorf("no skill is named %q; use a name listed under <skills>", name)
	}
	if path == "" {
		path = skillFile
	}
	if s.Builtin() {
		if filepath.Clean(filepath.FromSlash(path)) != skillFile {
			return "", fmt.Errorf("the skill %s comes with endmin and has no other files", s.Name)
		}
		return "<skill_content name=\"" + s.Name + "\">\n" + strings.TrimSpace(s.text().String()) + "\n</skill_content>", nil
	}
	file := filepath.Join(s.Dir, filepath.FromSlash(path))
	resolved, err := filepath.EvalSymlinks(file)
	if err != nil || !fspath.Within(s.Dir, resolved) || resolved == s.Dir {
		return "", fmt.Errorf("%s is not a file of the skill %s", path, s.Name)
	}
	for part := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		if secretPartRe.MatchString(part) {
			return "", fmt.Errorf("%s looks like a secret and is not read", path)
		}
	}
	f, err := os.Open(resolved)
	if err != nil {
		return "", err
	}
	skillText, err := io.ReadAll(io.LimitReader(f, maxSkillFile+1))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if len(skillText) > maxSkillFile {
		skillText = append(skillText[:maxSkillFile], cutShort...)
	}
	if filepath.Clean(filepath.FromSlash(path)) == skillFile {
		return content(s, body(skillText)), nil
	}
	return borrow.Own(skillText), nil
}

// skillDirVar is Claude Code's name for the folder of the skill running.
const skillDirVar = "${CLAUDE_SKILL_DIR}"

const cutShort = "\n[cut short]"

var skillDirVarBytes = []byte(skillDirVar)

const maxResources = 50

const (
	contentOpen           = "<skill_content name=\""
	contentNameEnd        = "\">\n"
	contentDirLabel       = "\n\nSkill directory: "
	contentDirNote        = "\nRelative paths in this skill are relative to the skill directory.\n"
	contentResourcesOpen  = "<skill_resources>\n"
	contentFileOpen       = "<file>"
	contentFileClose      = "</file>\n"
	contentResourcesClose = "</skill_resources>\n"
	contentClose          = "</skill_content>"
)

func appendSkillDir(out, text []byte, dir string) []byte {
	for {
		i := bytes.Index(text, skillDirVarBytes)
		if i < 0 {
			return appendLineFeeds(out, text)
		}
		out = appendLineFeeds(out, text[:i])
		out = append(out, dir...)
		text = text[i+len(skillDirVarBytes):]
	}
}

func appendLineFeeds(out, text []byte) []byte {
	start := 0
	for i := 0; i+1 < len(text); i++ {
		if text[i] != '\r' || text[i+1] != '\n' {
			continue
		}
		out = append(out, text[start:i]...)
		out = append(out, '\n')
		start = i + 2
		i++
	}
	if start == len(text) {
		return out
	}
	return append(out, text[start:]...)
}

// content is a skill as the Agent Skills guide has a harness hand it over:
// the body without front matter, where it lives, and its other files, which
// are read only when it points to them.
func content(s Skill, text []byte) string {
	files := resources(s.Dir)
	size := len(contentOpen) + len(s.Name) + len(contentNameEnd) + len(contentDirLabel) + len(s.Dir) + len(contentDirNote) + len(contentClose) +
		len(text) + bytes.Count(text, skillDirVarBytes)*len(s.Dir)
	if len(files) > 0 {
		size += len(contentResourcesOpen) + len(contentResourcesClose)
		for _, file := range files {
			size += len(contentFileOpen) + len(file) + len(contentFileClose)
		}
	}
	out := make([]byte, 0, size)
	out = append(out, contentOpen...)
	out = append(out, s.Name...)
	out = append(out, contentNameEnd...)
	start := len(out)
	out = appendSkillDir(out, text, s.Dir)
	out = append(out[:start], bytes.TrimSpace(out[start:])...)
	out = append(out, contentDirLabel...)
	out = append(out, s.Dir...)
	out = append(out, contentDirNote...)
	if len(files) > 0 {
		out = append(out, contentResourcesOpen...)
		for _, file := range files {
			out = append(out, contentFileOpen...)
			out = append(out, file...)
			out = append(out, contentFileClose...)
		}
		out = append(out, contentResourcesClose...)
	}
	out = append(out, contentClose...)
	return borrow.Own(out)
}

// resources lists the other files of a skill's folder, at most maxResources.
func resources(dir string) []string {
	var out []string
	walkErr := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || len(out) == maxResources {
			return filepath.SkipDir
		}
		name := entry.Name()
		if path != dir && (strings.HasPrefix(name, ".") || name == "node_modules" || secretPartRe.MatchString(name)) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if rel, relErr := filepath.Rel(dir, path); relErr == nil && entry.Type().IsRegular() && rel != skillFile {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if walkErr != nil {
		return out
	}
	return out
}

// Invoke is the prompt that runs the skill name for the user, with what they
// wrote after it; false when there is no such skill they may run.
func (g *Guide) Invoke(name, args string) (string, bool) {
	s, ok := g.Skill(name)
	if !ok || s.UserHidden {
		return "", false
	}
	body, err := g.Read(name, "")
	if err != nil {
		return "", false
	}
	expanded, used := expandArguments(body, strings.TrimSpace(args), s.Arguments)
	prompt := fmt.Sprintf("I am running the skill %s. Follow it for this request; read its other files with %s when it points to them.\n\n%s",
		s.Name, ReadSkillName, expanded)
	if args = strings.TrimSpace(args); args != "" && !used {
		prompt += "\n\nARGUMENTS: " + args
	}
	return prompt, true
}

var argumentRe = regexp.MustCompile(`\\\$|\$ARGUMENTS\[(\d+)\]|\$ARGUMENTS|\$(\d+)|\$([A-Za-z_][A-Za-z0-9_-]*)`)

// expandArguments puts what the user wrote after /name into the skill the
// way Claude Code does: $ARGUMENTS whole, $ARGUMENTS[N] and $N by position
// from 0, and $name by the arguments the front matter names; it says whether
// any of them took it. A position with no argument stays as written, a name
// with none is empty, and \$ is a plain $.
func expandArguments(text, args string, names []string) (string, bool) {
	fields := splitArguments(args)
	used := false
	out := argumentRe.ReplaceAllStringFunc(text, func(match string) string {
		groups := argumentRe.FindStringSubmatch(match)
		switch {
		case match == `\$`:
			return "$"
		case match == "$ARGUMENTS":
			used = true
			return args
		case groups[1] != "" || groups[2] != "":
			n, err := strconv.Atoi(groups[1] + groups[2])
			if err != nil || n >= len(fields) {
				return match
			}
			used = true
			return fields[n]
		}
		at := slices.Index(names, groups[3])
		if at < 0 {
			return match
		}
		used = true
		if at < len(fields) {
			return fields[at]
		}
		return ""
	})
	return out, used
}

// splitArguments splits args as a shell would, keeping quoted words whole.
func splitArguments(args string) []string {
	var out []string
	var word []rune
	quote, inWord := rune(0), false
	for _, r := range args {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			word = append(word, r)
		case r == '"' || r == '\'':
			quote, inWord = r, true
		case r == ' ' || r == '\t' || r == '\n':
			if inWord {
				out = append(out, string(word))
				word = word[:0]
				inWord = false
			}
		default:
			word = append(word, r)
			inWord = true
		}
	}
	if inWord {
		out = append(out, string(word))
	}
	return out
}

// retiredLead says that instructions for the role older releases called
// primary, which led every session the user talks to, reach role.
func retiredLead(name string, role spec.Role) bool {
	_, retired := spec.RetiredRole(name)
	return retired && role.Spec().Leads
}
