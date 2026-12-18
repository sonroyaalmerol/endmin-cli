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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// ReadSkillName is the tool that reads a skill.
const ReadSkillName = "read_skill"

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
	return []root{
		{dir: filepath.Join(g.cfg.RepoRoot, ".agents", "skills"), fromRepo: true},
		{dir: filepath.Join(g.cfg.RepoRoot, ".claude", "skills"), fromRepo: true},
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
	all := discover(g.roots())
	if _, allow := g.selection(); allow != nil {
		all = slices.DeleteFunc(all, func(s Skill) bool { return !slices.Contains(allow, s.Name) })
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

// Text is the guidance for audience, to follow a system prompt; empty when
// there is none.
func (g *Guide) Text(audience Audience) string {
	if g == nil {
		return ""
	}
	var out base.TextBuffer
	if instructions := g.instructions(audience); instructions != "" {
		out.Add("\n\n<instructions>\nThe user's standing instructions. Follow them, unless they conflict with the rules of this workflow, which win.\n", instructions, "</instructions>")
	}
	if catalog := g.catalog(false); catalog != "" {
		out.Add("\n\n<skills>\nSkills are instructions for particular kinds of work. When one fits what you are doing, read it with ", ReadSkillName,
			" before you start, and follow it. Its other files are read the same way, with path.\n", catalog, "</skills>")
	}
	return out.String()
}

// AgentText is Text for an agent that reads files with tools of its own,
// which is given the path of each skill instead of read_skill.
func (g *Guide) AgentText(audience Audience) string {
	if g == nil {
		return ""
	}
	var out base.TextBuffer
	if instructions := g.instructions(audience); instructions != "" {
		out.Add("\n\n<instructions>\nThe user's standing instructions. Follow them, unless they conflict with the rules of this task, which win.\n", instructions, "</instructions>")
	}
	if catalog := g.catalog(true); catalog != "" {
		out.Add("\n\n<skills>\nSkills are instructions for particular kinds of work. When one fits what you are doing, read its SKILL.md, at the path given, before you start, and follow it.\n", catalog, "</skills>")
	}
	return out.String()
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
			if err != nil || len(strings.TrimSpace(string(data))) == 0 {
				continue
			}
			text := strings.TrimSpace(string(data))
			if size+len(text) > maxRepoInstructions {
				text = text[:max(maxRepoInstructions-size, 0)] + "\n[cut short]"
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
		if name, ok := strings.CutPrefix(key, memory.AudienceRole); ok && role != "" && (name == role || strings.HasPrefix(role, name+"-")) {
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

// catalog lists the skills the models may pick, each with its description,
// shortened evenly when they all would not fit.
func (g *Guide) catalog(paths bool) string {
	var visible []Skill
	for _, s := range g.Skills() {
		if !s.ModelHidden {
			visible = append(visible, s)
		}
	}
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
func (g *Guide) Tool() llm.Tool {
	return llm.Tool{
		ToolSpec: llm.ToolSpec{
			Name:        ReadSkillName,
			Description: "Read a skill listed under <skills>: its SKILL.md, or with path another file of the skill's folder that SKILL.md points to.",
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["name"],"properties":{` +
				`"name":{"type":"string","description":"The skill's name"},` +
				`"path":{"type":"string","description":"A file of the skill's folder, relative to it; default SKILL.md"}}}`),
		},
		Parallel: true,

		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct{ Name, Path string }
			if err := llm.DecodeArgs(args, &in); err != nil {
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
	file := filepath.Join(s.Dir, filepath.FromSlash(path))
	resolved, err := filepath.EvalSymlinks(file)
	if err != nil || !base.Within(s.Dir, resolved) || resolved == s.Dir {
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
	data, err := io.ReadAll(io.LimitReader(f, maxSkillFile+1))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	text := string(data)
	if len(data) > maxSkillFile {
		text = string(data[:maxSkillFile]) + "\n[cut short]"
	}
	return text, nil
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
	prompt := fmt.Sprintf("I am running the skill %s. Follow it for this request; read its other files with %s when it points to them.\n\n<skill name=%q>\n%s\n</skill>",
		s.Name, ReadSkillName, s.Name, strings.TrimSpace(body))
	if args = strings.TrimSpace(args); args != "" {
		prompt += "\n\n" + args
	}
	return prompt, true
}
