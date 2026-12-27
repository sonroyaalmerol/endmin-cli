package guide

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/skillsource"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

const CmdInstructions = "instructions"

const (
	trustTitleFmt = "This repository has its own instructions for AI agents:\n%s\n\nThey were written by whoever wrote the repository. Should the models follow them in this repository? The answer is kept; /" + CmdInstructions + " changes it."
	TrustYes      = "Follow them"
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

type SkillSettings interface {
	SkillRoots() []string
	SkillAllowlist() []string
	SkillSources() []string
}

type Host interface {
	SessionID() string
	HasUI() bool
	Away() bool
	TypeName() string
	TypeHasCommand(name string) bool
	IsCommand(text string) bool
	UserContext() context.Context
	Spawn(func()) bool
	EmitError(sessionID, message string)
	Notify(level, message string)
	Select(ctx context.Context, title string, options []string) (string, bool)
	SelectAt(ctx context.Context, title string, options []string, cursor string) (string, bool)
	RequestEditor(ctx context.Context, title, content string) (string, bool)
	RecordSkillInvoked(name string)
	Types() []adapter.Type
	SkillKeeper() *skillsource.Keeper
	LastRequest() (id, text string, ok bool)
}

type skillHints struct {
	request string
	names   map[string]bool
}

type Session struct {
	*guidance.Guide
	host             Host
	store            *memory.Store
	hintMu           sync.Mutex
	hints            map[string]*skillHints
	instructing      atomic.Bool
	installingSkills atomic.Bool
}

func New(host Host, store *memory.Store, agentDir, cwd string, settings SkillSettings) *Session {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	cfg := guidance.Config{Store: store, AgentDir: agentDir, Home: home, RepoRoot: RepoRoot(cwd), Cwd: cwd}
	if settings != nil {
		cfg.Selection = func() ([]string, []string) { return settings.SkillRoots(), settings.SkillAllowlist() }
		cfg.Installed = func() []guidance.Folder { return skillsource.Folders(agentDir, settings.SkillSources()) }
	}
	return &Session{Guide: guidance.New(cfg), host: host, store: store}
}

func RepoRoot(dir string) string {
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

// Lead is the guidance of the session the user talks to, led by role.
func (s *Session) Lead(role spec.Role) prompt.Text {
	return s.Guide.Text(guidance.Audience{Workflow: s.host.TypeName(), Role: role})
}

func (s *Session) WithSkillHint(session, text string) string {
	id, reqText, ok := s.host.LastRequest()
	if !ok {
		return text
	}
	s.hintMu.Lock()
	defer s.hintMu.Unlock()
	if s.hints == nil {
		s.hints = make(map[string]*skillHints)
	}
	h := s.hints[session]
	if h == nil {
		h = &skillHints{names: make(map[string]bool)}
		s.hints[session] = h
	} else if h.request == id {
		return text
	}
	h.request = id
	if strings.Contains(text, "<skill_content ") {
		return text
	}
	if hint := s.Guide.Matches(reqText, h.names).String(); hint != "" {
		return hint + "\n\n" + text
	}
	return text
}

func (s *Session) SettleTrust(ctx context.Context) bool {
	if _, decided := s.Guide.Trust(); decided || !s.host.HasUI() || s.host.Away() {
		return false
	}
	brings := s.Guide.RepoBrings()
	if len(brings) == 0 {
		return false
	}
	if len(brings) > trustListMax {
		brings = append(brings[:trustListMax], fmt.Sprintf("and %d more", len(brings)-trustListMax))
	}
	answer, ok := s.host.Select(ctx, fmt.Sprintf(trustTitleFmt, "- "+strings.Join(brings, "\n- ")), []string{TrustYes, trustNo})
	if !ok {
		return false
	}
	if err := s.Guide.SetTrust(answer == TrustYes); err != nil {
		s.host.Notify(spec.LevelWarning, err.Error())
		return false
	}
	return answer == TrustYes
}

func (s *Session) SkillPrompt(text string) (string, bool) {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "$") {
		name, args, _ := strings.Cut(trimmed[1:], " ")
		return s.invokeSkill(name, args)
	}
	if !strings.HasPrefix(trimmed, "/") {
		return "", false
	}
	name, args, _ := strings.Cut(trimmed[1:], " ")
	if s.host.IsCommand(trimmed) || s.host.TypeHasCommand(name) {
		return "", false
	}
	return s.invokeSkill(name, args)
}

func (s *Session) invokeSkill(name, args string) (string, bool) {
	text, ok := s.Guide.Invoke(name, args)
	if ok {
		s.host.RecordSkillInvoked(name)
	}
	return text, ok
}

func (s *Session) RequestInstructions() {
	if !s.host.HasUI() {
		s.host.EmitError(s.host.SessionID(), "/"+CmdInstructions+" needs someone to answer")
		return
	}
	if !s.instructing.CompareAndSwap(false, true) {
		return
	}
	if !s.host.Spawn(func() {
		defer s.instructing.Store(false)
		if err := s.editInstructions(s.host.UserContext()); err != nil {
			s.host.EmitError(s.host.SessionID(), err.Error())
		}
	}) {
		s.instructing.Store(false)
	}
}

func (s *Session) editInstructions(ctx context.Context) error {
	if s.store == nil {
		return fmt.Errorf("/%s: persistent memory, where instructions are kept, is not available", CmdInstructions)
	}
	scopes := []string{scopeUser, scopeRepo}
	if len(s.Guide.RepoBrings()) > 0 {
		scopes = append(scopes, scopeRepoOwn)
	}
	scope, ok := s.host.Select(ctx, instructionsScopeTitle, scopes)
	if !ok {
		return nil
	}
	if scope == scopeRepoOwn {
		return s.retrust(ctx)
	}
	audiences, labels := instructionAudiences(s.host.Types())
	picked, ok := s.host.Select(ctx, audienceTitle, labels)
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
	current, err := s.store.InstructionsFor(store, audience)
	if err != nil {
		return err
	}
	answer, ok := s.host.RequestEditor(ctx, fmt.Sprintf(instructionsEditFmt, strings.ToLower(scope), strings.ToLower(picked)), current)
	if !ok {
		return nil
	}
	if err := s.store.SetInstructionsFor(store, audience, answer); err != nil {
		return err
	}
	s.host.Notify(spec.LevelInfo, instructionsSavedFmt)
	return nil
}

func (s *Session) retrust(ctx context.Context) error {
	trusted, _ := s.Guide.Trust()
	state := "are not followed"
	if trusted {
		state = "are followed"
	}
	answer, ok := s.host.Select(ctx, "This repository's own AGENTS.md and skills "+state+":\n- "+strings.Join(s.Guide.RepoBrings(), "\n- "), []string{TrustYes, trustNo})
	if !ok {
		return nil
	}
	if err := s.Guide.SetTrust(answer == TrustYes); err != nil {
		return err
	}
	s.host.Notify(spec.LevelInfo, instructionsSavedFmt)
	return nil
}

func instructionAudiences(types []adapter.Type) (keys, labels []string) {
	keys, labels = []string{""}, []string{audienceEveryone}
	for _, t := range types {
		keys = append(keys, "workflow:"+t.Name)
		labels = append(labels, fmt.Sprintf(audienceWorkflowFmt, t.Title))
	}
	for _, role := range spec.AllRoles {
		if s := role.Spec(); s.Stage != "" || s.Leads {
			keys = append(keys, "role:"+role.String())
			labels = append(labels, fmt.Sprintf(audienceRoleFmt, s.Label, s.Hint))
		}
	}
	return keys, labels
}

type SkillCommand struct{ Name, Description string }

func SkillCommands(agentDir, cwd string, settings SkillSettings, reserved map[string]bool) []SkillCommand {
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
		if !s.UserHidden && !reserved[s.Name] {
			out = append(out, SkillCommand{Name: s.Name, Description: s.Description})
		}
	}
	return out
}
