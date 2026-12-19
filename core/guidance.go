package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/skillsource"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// The user's guidance, instructions and skills, reaches every model through
// one guidance.Guide: the primary model in its session prompt, with
// read_skill among the host's tools, and every worker through worker.RunLoop.

// SkillSettings are the user's settings for skills.
type SkillSettings interface {
	// SkillRoots, when set, are the only folders skills are looked for in.
	SkillRoots() []string
	// SkillAllowlist, when set, are the only skills that may be used.
	SkillAllowlist() []string
	// SkillSources are the GitHub URLs skills are installed from.
	SkillSources() []string
}

// CmdInstructions is the slash command that edits the user's standing
// instructions and whether the repository's own are used.
const CmdInstructions = "instructions"

const (
	trustTitleFmt = "This repository has its own instructions for AI agents:\n%s\n\nThey were written by whoever wrote the repository. Should the models follow them in this repository? The answer is kept; /" + CmdInstructions + " changes it."
	trustYes      = "Follow them"
	trustNo       = "Don't follow them"
	trustListMax  = 12

	instructionsScopeTitle = "Which instructions?"
	scopeUser              = "Mine, in every repository"
	scopeRepo              = "Mine, for this repository only"
	scopeRepoOwn           = "This repository's own AGENTS.md and skills"
	audienceTitle          = "Which models follow them?"
	audienceEveryone       = "Every model"
	audienceWorkflowFmt    = "The %s workflow"
	audienceRoleFmt        = "%s workers: %s"
	instructionsEditFmt    = "Instructions of %s, for %s. Leave it empty to remove them."
	instructionsSavedFmt   = "Saved. New sessions and workers follow them from now on; the model of this session keeps the instructions it started with."
)

// newGuide is the guide of a session in cwd.
func newGuide(h *Host) *guidance.Guide {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	cfg := guidance.Config{Store: h.mem, AgentDir: h.opts.AgentDir, Home: home, RepoRoot: repoRoot(h.opts.Cwd), Cwd: h.opts.Cwd}
	if skills := h.opts.Skills; skills != nil {
		cfg.Selection = func() ([]string, []string) { return skills.SkillRoots(), skills.SkillAllowlist() }
		cfg.Installed = func() []guidance.Folder { return skillsource.Folders(h.opts.AgentDir, skills.SkillSources()) }
	}
	return guidance.New(cfg)
}

// repoRoot is the root of the Git work tree holding dir, or none.
func repoRoot(dir string) string {
	for dir != "" {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
	return ""
}

// primaryGuidance is the guidance of the session's primary model.
func (h *Host) primaryGuidance() prompt.Text {
	return h.guide.Text(guidance.Audience{Workflow: h.driver.TypeName(), Role: spec.Primary})
}

// withSkillHint uses the request behind a workflow kickoff, which can be
// just an instruction to read a task file. Keep hints out of stored user text.
func (h *Host) withSkillHint(session, text string) string {
	req := h.lastRequest.Load()
	if req == nil || (h.skillHintRequest == req.id && h.skillHintSession == session) {
		return text
	}
	h.skillHintRequest, h.skillHintSession = req.id, session
	if strings.Contains(text, "<skill_content ") {
		return text
	}
	if hint := h.guide.Matches(req.text).String(); hint != "" {
		return hint + "\n\n" + text
	}
	return text
}

// settleTrust asks, before the first message, whether the repository's own
// AGENTS.md and skills may guide the models, when it has any and nobody has
// answered for it yet. It says whether the session must start again to
// follow them. Without someone to ask, they are not used.
func (h *Host) settleTrust(ctx context.Context) bool {
	if _, decided := h.guide.Trust(); decided || !h.HasUI() || h.Away() {
		return false
	}
	brings := h.guide.RepoBrings()
	if len(brings) == 0 {
		return false
	}
	if len(brings) > trustListMax {
		brings = append(brings[:trustListMax], fmt.Sprintf("and %d more", len(brings)-trustListMax))
	}
	answer, ok := h.Select(ctx, fmt.Sprintf(trustTitleFmt, "- "+strings.Join(brings, "\n- ")), []string{trustYes, trustNo})
	if !ok {
		return false
	}
	if err := h.guide.SetTrust(answer == trustYes); err != nil {
		h.Notify(LevelWarning, err.Error())
		return false
	}
	return answer == trustYes
}

// skillPrompt is the prompt that runs the skill text names, as /name and what
// follows; false when text runs no skill.
func (h *Host) skillPrompt(text string) (string, bool) {
	trimmed := strings.TrimSpace(text)
	// $name runs a skill as in Codex; /name as in Claude Code.
	if strings.HasPrefix(trimmed, "$") {
		name, args, _ := strings.Cut(trimmed[1:], " ")
		return h.invokeSkill(name, args)
	}
	if !strings.HasPrefix(trimmed, "/") {
		return "", false
	}
	name, args, _ := strings.Cut(trimmed[1:], " ")
	if _, _, command := parseCommand(trimmed); command || h.typeHasCommand(name) {
		return "", false
	}
	return h.invokeSkill(name, args)
}

// invokeSkill is the prompt of the skill the user ran, recorded as run.
func (h *Host) invokeSkill(name, args string) (string, bool) {
	text, ok := h.guide.Invoke(name, args)
	if ok {
		h.recordEvent(metrics.EventSkillInvoked, name, "")
	}
	return text, ok
}

// requestInstructions opens /instructions beside the queue loop, so it works
// during a turn. A second request while it is open is ignored.
func (h *Host) requestInstructions() {
	if !h.HasUI() {
		h.emitError(h.SessionID(), "/"+CmdInstructions+" needs someone to answer")
		return
	}
	if !h.instructing.CompareAndSwap(false, true) {
		return
	}
	if !h.spawn(func() {
		defer h.instructing.Store(false)
		if err := h.editInstructions(askUser(h.driverCtx)); err != nil {
			h.emitError(h.SessionID(), err.Error())
		}
	}) {
		h.instructing.Store(false)
	}
}

func (h *Host) editInstructions(ctx context.Context) error {
	if h.mem == nil {
		return fmt.Errorf("/%s: persistent memory, where instructions are kept, is not available", CmdInstructions)
	}
	scopes := []string{scopeUser, scopeRepo}
	if len(h.guide.RepoBrings()) > 0 {
		scopes = append(scopes, scopeRepoOwn)
	}
	scope, ok := h.Select(ctx, instructionsScopeTitle, scopes)
	if !ok {
		return nil
	}
	if scope == scopeRepoOwn {
		return h.retrust(ctx)
	}
	audiences, labels := instructionAudiences()
	picked, ok := h.Select(ctx, audienceTitle, labels)
	if !ok {
		return nil
	}
	audience := ""
	for i, label := range labels {
		if label == picked {
			audience = audiences[i]
		}
	}
	store := "user"
	if scope == scopeRepo {
		store = "repo"
	}
	current, err := h.mem.InstructionsFor(store, audience)
	if err != nil {
		return err
	}
	answer, ok := h.requestUI(ctx, "editor", func(id string) uiRequest {
		return uiRequest{RequestID: id, Kind: "editor", Title: fmt.Sprintf(instructionsEditFmt, strings.ToLower(scope), strings.ToLower(picked)), Content: current}
	})
	if !ok || !answer.ok {
		return nil
	}
	if err := h.mem.SetInstructionsFor(store, audience, answer.value); err != nil {
		return err
	}
	h.Notify(LevelInfo, instructionsSavedFmt)
	return nil
}

// retrust asks again whether the repository's own guidance is followed.
func (h *Host) retrust(ctx context.Context) error {
	trusted, _ := h.guide.Trust()
	state := "are not followed"
	if trusted {
		state = "are followed"
	}
	answer, ok := h.Select(ctx, "This repository's own AGENTS.md and skills "+state+":\n- "+strings.Join(h.guide.RepoBrings(), "\n- "), []string{trustYes, trustNo})
	if !ok {
		return nil
	}
	if err := h.guide.SetTrust(answer == trustYes); err != nil {
		return err
	}
	h.Notify(LevelInfo, instructionsSavedFmt)
	return nil
}

// instructionAudiences are who instructions can be for, with how each is
// shown.
func instructionAudiences() (keys, labels []string) {
	keys, labels = []string{""}, []string{audienceEveryone}
	for _, t := range Types() {
		keys = append(keys, "workflow:"+t.Name)
		labels = append(labels, fmt.Sprintf(audienceWorkflowFmt, t.Title))
	}
	for _, role := range spec.AllRoles {
		if s := role.Spec(); s.Stage != "" || role == spec.Primary {
			keys = append(keys, "role:"+role.String())
			labels = append(labels, fmt.Sprintf(audienceRoleFmt, s.Label, s.Hint))
		}
	}
	return keys, labels
}

// SkillCommand is a skill the user can run as a slash command.
type SkillCommand struct{ Name, Description string }

// SkillCommands are the user's own skills, for a frontend to offer as slash
// commands before a session runs; a repository's skills join them once it
// is trusted, which only a session can tell.
func SkillCommands(agentDir, cwd string, settings SkillSettings) []SkillCommand {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	cfg := guidance.Config{AgentDir: agentDir, Home: home, Cwd: cwd}
	if settings != nil {
		cfg.Roots, cfg.Allow = settings.SkillRoots(), settings.SkillAllowlist()
		installed := skillsource.Folders(agentDir, settings.SkillSources())
		cfg.Installed = func() []guidance.Folder { return installed }
	}
	var out []SkillCommand
	for _, s := range guidance.New(cfg).Skills() {
		if !s.UserHidden && !commandNames[s.Name] {
			out = append(out, SkillCommand{Name: s.Name, Description: s.Description})
		}
	}
	return out
}
