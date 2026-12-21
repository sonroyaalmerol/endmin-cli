package coding

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/access"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/frontend"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/browser"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"
	glossarytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/glossary"
	memorytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/evidence"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/fastbreaker"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/rules"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/workers"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

type Config struct {
	AgentDir string
	Models   func() spec.ModelConfig
	Secrets  llm.SecretSource
	// ToModel is what everything the workers read passes.
	ToModel *modelio.Gate
	// AgentLoop runs workers on models that come as an agent process.
	AgentLoop adapter.AgentLoop
	// Watch records what workers change; see adapter.Deps.
	Watch func(ctx context.Context, tool string, args json.RawMessage) (done func())
	// Guide is the user's guidance, which every worker gets.
	Guide     *guidance.Guide
	Events    func(kind string, data any)
	Scope     ScopeJudge
	ScopeTurn ScopeTurn
	// Strike strikes out what a check of the stage found that is plainly
	// right; nil leaves all it found.
	Strike Striker
	// Rewrite rewrites what a check of the run's prose found; nil leaves the
	// prose as the fixes that need no judgement made it.
	Rewrite Rewriter
	// Setting reads a setting by its key; nil reads none.
	Setting func(key string) string
	// Memory is the persistent user and repo memory store, opened by the host
	// under the agent directory. A nil store degrades every memory tool to a
	// clean error instead of failing the session.
	Memory   *memory.Store
	Env      []string
	Registry *agent.BackendRegistry
	// Metrics receives the token, tool and failover events of every worker;
	// nil discards them.
	Metrics metrics.Recorder
	// Finish hands a run that is over back to home; see adapter.Deps.
	Finish func(adapter.Finished)
}

// ModelConfig is the model config as it is now; empty without Models.
func (c Config) ModelConfig() spec.ModelConfig {
	if c.Models == nil {
		return spec.ModelConfig{}
	}
	return c.Models()
}

// Striker strikes out, of what a fixed rule found, what is plainly right.
type Striker interface {
	ByProducts(ctx context.Context, command string, files []string) ([]bool, error)
	Planned(ctx context.Context, plan string, files []string) ([]bool, error)
}

// Rewriter has a reviewer rewrite passages under rules, keeping only what
// check lets through.
type Rewriter interface {
	Rewrite(ctx context.Context, rules prompt.Text, texts, notes []string, check func(old, rewritten string) error, unchanged func(error) bool) ([]string, error)
}

type ScopeJudge interface {
	Judge(ctx context.Context, task string, o spec.StageOutput) (spec.Verdict, string, error)
}

type ScopeTurn interface {
	Turn(ctx context.Context, stage, contract, summary string) (bool, string, error)
}

type queuedTask struct {
	Task      string
	SessionID string
	Stage     int
	Context   *string
	// Earlier is the finished run a follow-up refers to; its last handoff
	// goes to the new run's Research.
	Earlier string
}

type Engine struct {
	host spec.Host
	// browser is the session's web browser, for the primary model and the
	// implementer.
	browser *browser.Browser
	// studio is the primary model's design tool; an implementer has its own.
	studio *design.Studio
	// look is whether the primary model has looked at the UI the implementer
	// changed.
	look *frontend.Look
	// overNote is what the next stage is told of a handoff that was too long.
	overNote string
	runner   adapter.Runner
	cfg      Config
	agentDir string
	store    workflow.Store
	discover *DiscoverWorker
	impl     *ImplementWorker
	verify   verifier
	ledger   *failover.Ledger
	evidence *evidence.Recorder
	fast     *fastbreaker.Breaker

	mu             sync.Mutex
	scopeMu        sync.Mutex
	queued         *queuedTask
	handoffReady   string
	handoffRejects map[string]int
	plansChecked   map[string]bool // by run, see frontendGate
	baseTools      []string
	scopeTurns     map[string]*scopeTurnState
	// scopeChecks is the check that runs beside the work, if one does, and
	// stopScope ends it.
	scopeChecks sync.WaitGroup
	scopeBusy   atomic.Bool
	stopScope   atomic.Pointer[context.CancelFunc]
}

func New(host spec.Host, runner adapter.Runner, doer llm.Doer, cfg Config) *Engine {
	agentDir := cfg.AgentDir
	if agentDir == "" && host != nil {
		agentDir = host.AgentDir()
	}
	if runner == nil {
		runner = execrun.Runner{}
	}
	if doer == nil {
		doer = llm.DefaultDoer()
	}
	web := browser.New(browser.Deps{Approver: browserApprover(host), Dir: browserDir(agentDir)})
	look := &frontend.Look{}
	deps := Deps{
		Host:     host,
		Runner:   runner,
		Doer:     doer,
		Store:    workflow.New(agentDir, Contracts()),
		Config:   WorkerConfig{Ask: asker(host), Models: cfg.Models, Secrets: cfg.Secrets, ToModel: cfg.ToModel, AgentLoop: cfg.AgentLoop, Watch: cfg.Watch, Browser: web, Look: look, Env: cfg.Env, Registry: cfg.Registry, Memory: cfg.Memory, Metrics: cfg.Metrics},
		Agy:      NewAgyCatalog(runner),
		Loop:     NewReviewLoop(),
		Monitor:  worker.NewMonitor(host, agentDir).Guided(cfg.Guide, Name),
		Registry: cfg.Registry,
		Memory:   cfg.Memory,
	}
	e := &Engine{
		host:           host,
		browser:        web,
		studio:         design.New(design.Deps{Root: projectRoot(host), Renderer: web, Watch: cfg.Watch, Teach: true}),
		look:           look,
		runner:         runner,
		cfg:            cfg,
		agentDir:       agentDir,
		store:          deps.Store,
		discover:       NewDiscoverWorker(deps),
		impl:           NewImplementWorker(deps),
		ledger:         failover.NewLedger(nil),
		handoffRejects: map[string]int{},
	}
	e.verify = e.reviewHandoff
	e.evidence = evidence.New(evidence.Config{
		Store:            deps.Store,
		AgentDir:         agentDir,
		Env:              cfg.Env,
		Emit:             e.emit,
		EvidenceConfig:   func() spec.EvidenceConfig { return cfg.ModelConfig().EvidenceConfig() },
		LiveMarker:       e.liveMarker,
		RunCwd:           e.runCwd,
		PendingDiff:      e.pendingDiff,
		CodeGraphOptions: e.codeGraphOptions,
		InGit:            e.inGit,
		StageName:        stageName,
		HasUI:            func() bool { return host != nil && host.HasUI() },
		Select: func(ctx context.Context, title string, options []string) (string, bool) {
			return host.Select(ctx, title, options)
		},
	})
	e.fast = fastbreaker.New(fastbreaker.Config{
		Store:       deps.Store,
		AgentDir:    agentDir,
		Env:         cfg.Env,
		ModelConfig: cfg.ModelConfig,
		Cwd:         func() string { return e.host.Cwd() },
		Changes: func(tool string, input map[string]any) bool {
			return changes(adapter.ToolCallEvent{ToolName: tool, Input: input})
		},
		Emit:         e.emit,
		Notify:       func(level, msg string) { e.host.Notify(level, msg) },
		LiveMarker:   e.liveMarker,
		Jump:         e.jumpLocked,
		SessionID:    func() string { return e.host.SessionID() },
		Idle:         func() bool { return e.host.IsIdle() },
		Transition:   e.emitTransition,
		HandoffReady: e.setHandoffReady,
		TakeReady:    e.takeHandoffReady,
		SendAuto:     func() { e.host.SendUserMessage(NextAuto, spec.SendOpts{ExpandTemplates: true}) },
		Control:      fastBreakerControl,
		Allowed:      fastBreakerAllowed,
		StageName:    stageName,
	})
	return e
}

// asker is nil without a host, so that a worker without one refuses risky
// commands.
func asker(host spec.Host) guard.Asker {
	if host == nil {
		return nil
	}
	return host
}

func projectRoot(host spec.Host) string {
	if host == nil {
		return ""
	}
	return host.Cwd()
}

func browserDir(agentDir string) string { return filepath.Join(agentDir, "playwright") }

// ScreenshotDir is where the browser tool saves what it showed the model.
// asker is the user, when there is one to ask.
func (e *Engine) asker() risk.Asker {
	if !e.host.HasUI() {
		return nil
	}
	return e.host
}

func ScreenshotDir(agentDir string) string { return browser.ScreenshotDir(browserDir(agentDir)) }

func Describe(models spec.ModelConfig) adapter.Description {
	return adapter.Description{Tools: toolSpecs(models), Commands: commandSpecs()}
}

func (e *Engine) Describe() adapter.Description {
	desc := Describe(e.cfg.ModelConfig())
	marker, live := e.liveMarker()
	if !live {
		return desc
	}
	schema, ok := spec.LookupSchema(stageID(marker.Stage))
	if !ok {
		return desc
	}
	desc.Tools = slices.Clone(desc.Tools)
	for i, spec := range desc.Tools {
		if spec.Name != ToolWorkflowHandoff {
			continue
		}
		desc.Tools[i].Parameters = handoffSchema(schema.OutcomeEnum())
	}
	return desc
}

func (e *Engine) Execute(ctx context.Context, tool, callID string, params json.RawMessage, onUpdate adapter.Update) (adapter.ToolResult, error) {
	switch tool {
	case ToolWorkflowControl:
		return e.workflowControl(ctx, params)
	case ToolWorkflowHandoff:
		return e.workflowHandoff(ctx, params, onUpdate)
	case ToolWorkflowRead:
		return e.workflowRead(params)
	case ToolWorkflowHandoffRead:
		return e.workflowHandoffRead(params)
	case ToolWorkflowLs:
		return e.workflowLs(params)
	case ToolWorkflowGrep:
		return e.workflowGrep(ctx, params)
	case ToolWorkflowCheck:
		result, err := e.workflowCheck(ctx, params)
		if marker, ok := e.liveMarker(); ok && err == nil && marker.Stage == workflow.StageExecute {
			result.Text += rules.Open(rules.CheckFmt, e.impl.deps.rules.Findings(ctx, marker.ID))
		}
		return result, err
	case ToolWorkflowEvidence:
		return e.workflowEvidence(ctx, params)
	case glossarytool.Name:
		return glossarytool.Run(ctx, glossarytool.Deps{Root: glossary.Root(projectRoot(e.host)), Env: e.cfg.Env, Judge: classifier.NewScopeChecker(e.cfg.ModelConfig(), e.host), Asker: e.asker()}, params, onUpdate)
	case design.Name:
		text, images, err := e.studio.Tool().Call(ctx, params)
		if err != nil {
			if ctx.Err() != nil {
				return adapter.ToolResult{}, ctx.Err()
			}
			return adapter.ToolResult{Text: err.Error(), IsError: true}, nil
		}
		return adapter.ToolResult{Text: text, Images: images}, nil
	case browser.Name:
		text, images, err := e.browser.Tool().Call(ctx, params)
		if err != nil {
			if ctx.Err() != nil {
				return adapter.ToolResult{}, ctx.Err()
			}
			return adapter.ToolResult{Text: err.Error(), IsError: true}, nil
		}
		e.look.Browsed(string(params))
		return adapter.ToolResult{Text: text, Images: images}, nil
	case ToolMemoryRead:
		return memorytool.Read(e.cfg.Memory, params)
	case ToolMemoryWrite:
		return memorytool.Write(ctx, e.cfg.Memory, params)
	case ToolGetSymbols:
		return e.getSymbols(ctx, params)
	case ToolCodeSymbols:
		return e.codeSymbols(ctx, params)
	case ToolCodeDefinition:
		return e.codeDefinition(ctx, params)
	case ToolCodeCallers:
		return e.codeCallers(ctx, params)
	case ToolCodeCallees:
		return e.codeCallees(ctx, params)
	case ToolCodeImpact:
		return e.codeImpact(ctx, params)
	case ToolDiscoverWorkerName:
		var p DiscoverParams
		if err := json.Unmarshal(params, &p); err != nil {
			return adapter.ToolResult{}, err
		}
		if reviewWorkerCall(p) {
			p.Evidence = e.reviewEvidenceFor(ctx, p.RunID)
		}
		res, err := e.discover.Execute(ctx, p, onUpdate)
		if err != nil || res.IsError {
			e.recordScoutFailure(p.RunID)
		}
		return res, err
	case ToolImplementWorkerName:
		var p ImplementParams
		if err := json.Unmarshal(params, &p); err != nil {
			return adapter.ToolResult{}, err
		}
		if p.RunID == "" {
			if marker, live := e.liveMarker(); live {
				p.RunID = marker.ID
			}
		}
		res, _, err := e.implementPass(ctx, p, onUpdate)
		return res, err
	case ToolImplementPlanName:
		var p PlanParams
		if err := json.Unmarshal(params, &p); err != nil {
			return adapter.ToolResult{}, err
		}
		if p.RunID == "" {
			if marker, live := e.liveMarker(); live {
				p.RunID = marker.ID
			}
		}
		return e.implementPlan(ctx, p, onUpdate)
	case ToolRefineWorkerName:
		var p RefineParams
		if err := json.Unmarshal(params, &p); err != nil {
			return adapter.ToolResult{}, err
		}
		if p.RunID == "" {
			if marker, live := e.liveMarker(); live {
				p.RunID = marker.ID
			}
		}
		if lines, small := e.smallChange(ctx, p.RunID); small {
			return adapter.ToolResult{Text: fmt.Sprintf(RefineSkippedFmt, lines)}, nil
		}
		pass := e.watchPass(ctx, p.RunID)
		res, err := e.impl.Refine(ctx, p, onUpdate)
		changed := pass.done(ctx)
		if err == nil && !res.IsError {
			err = e.reviewPass(ctx, p.RunID, RefineInstructions+"\n"+p.Focus, changed, &res, onUpdate)
			res.Text += passChanged(changed) + e.builtLeft(ctx, changed)
		}
		e.recordImplementResult(p.RunID, res, err)
		return res, err
	}
	return adapter.ToolResult{}, fmt.Errorf(ErrUnknownToolFmt, tool)
}

func (e *Engine) RunCommand(ctx context.Context, name, args string) error {
	switch name {
	case CmdWorkflow:
		return e.cmdWorkflow(ctx, args)
	case CmdWorkflowBegin:
		return e.cmdWorkflowBegin(ctx, args)
	case CmdWorkflowNext:
		return e.cmdWorkflowNext(ctx, args)
	case worker.LogsCommand:
		return e.discover.BrowseLogs(ctx)
	}
	return fmt.Errorf(ErrUnknownCommandFmt, name)
}

func (e *Engine) implementPass(ctx context.Context, p ImplementParams, onUpdate adapter.Update) (adapter.ToolResult, []string, error) {
	var baseline error
	if p.RunID != "" {
		retried, err := e.retryMissedReview(ctx, p.RunID, onUpdate)
		if err != nil {
			return adapter.ToolResult{}, nil, err
		}
		if verdict, open := e.passVerdict(p.RunID); retried && verdict == passChanges {
			return adapter.ToolResult{Text: fmt.Sprintf(PassReviewFirstFmt, open), IsError: true}, nil, nil
		}
		p.Prompt += e.preparePrograms(ctx)
		baseline = e.beginRun(ctx, p.RunID)
	}
	pass := e.watchPass(ctx, p.RunID)
	res, err := e.impl.Execute(ctx, p, onUpdate)
	changed := pass.done(ctx)
	if err == nil && baseline != nil {
		res.Text += fmt.Sprintf(baselineFailedFmt, baseline)
	}
	if err == nil && p.RunID != "" {
		res.Text += e.checkPlanned(ctx, p.RunID)
	}
	if p.RunID != "" && len(changed) > 0 && (err != nil || res.IsError) {
		_, saveErr := e.store.UpdateState(p.RunID, func(s *workflow.State) {
			s.PassReviewFiles = mergeSorted(s.PassReviewFiles, changed)
			if s.PassReviewPending == "" {
				s.PassReviewPending = PassReviewWaiting
			}
		})
		err = errors.Join(err, saveErr)
	}
	if err == nil && !res.IsError {
		err = e.reviewPass(ctx, p.RunID, p.Prompt, changed, &res, onUpdate)
		res.Text += passChanged(changed) + e.builtLeft(ctx, changed)
	}
	if calls, ok := e.recordImplementResult(p.RunID, res, err); ok && err == nil {
		res.Text += fmt.Sprintf(workflow.ImplementBudgetFmt, calls, workflow.MaxImplementCalls)
	}
	return res, changed, err
}

// preparePrograms gets what the project's checks run before a worker starts,
// and is what to tell the worker about the rest.
func (e *Engine) preparePrograms(ctx context.Context) string {
	var missing []string
	for _, name := range projectcheck.Programs(e.host.Cwd()) {
		if err := base.EnsureProgram(ctx, name); err != nil {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf(MissingProgramsFmt, strings.Join(missing, ", "))
}

func passChanged(changed []string) string {
	if len(changed) == 0 {
		return ""
	}
	return fmt.Sprintf(PassChangedFmt, strings.Join(changed, "\n"))
}

func reviewWorkerCall(p DiscoverParams) bool {
	if p.Stage == string(spec.Reviewer.Spec().Stage) || len(p.ReviewPaths) > 0 {
		return true
	}
	return p.Stage == "" && spec.IsAntigravity(p.Model)
}

func (e *Engine) inGit(ctx context.Context, cwd string) bool {
	_, err := git.Open(cwd).Head(ctx)
	return err == nil
}

func (e *Engine) queuedFor(sessionID string) *queuedTask {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.queued == nil || e.queued.SessionID != sessionID {
		return nil
	}
	task := *e.queued
	return &task
}

func (e *Engine) hasQueued() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.queued != nil
}

func (e *Engine) setQueued(task *queuedTask) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.queued = task
}

func (e *Engine) clearQueued() {
	e.setQueued(nil)
}

func (e *Engine) takeHandoffReady(sessionID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.handoffReady != sessionID {
		return false
	}
	e.handoffReady = ""
	return true
}

// setHandoffReady also drops the steering queued for the stage: each would
// start a turn after the handoff, and the agent answers it by handing off again.
func (e *Engine) setHandoffReady(sessionID string) {
	e.mu.Lock()
	e.handoffReady = sessionID
	e.mu.Unlock()
	e.host.DropSteering()
}

// RestoresSession says the run's store is what a lost session is carried on
// from: OnResume starts the stage again, or moves on from its saved outcome.
func (e *Engine) RestoresSession() bool { return true }

// RestartsOnResume says a run resumed without its agent session starts its
// stage again in a new one, so the host need not open a session before.
func (e *Engine) RestartsOnResume() bool {
	marker, ok := workflow.StageMarker(e.host)
	if !ok {
		return false
	}
	saved, err := e.store.ReadState(marker.ID)
	if err != nil || !workflow.ValidStage(saved.Stage) {
		return false
	}
	return !saved.Completed && !saved.Cancelled && !saved.Escalated && saved.Outcome == "" && !pendingJump(saved)
}

func (e *Engine) OnResume(ctx context.Context, ev adapter.ResumeEvent) bool {
	e.resetRuntimeState()
	e.syncSession()
	marker, ok := workflow.StageMarker(e.host)
	if !ok {
		return ev.Interrupted
	}
	saved, err := e.store.ReadState(marker.ID)
	if err != nil {
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyResumeReadFmt, err))
		return false
	}
	if !workflow.ValidStage(saved.Stage) {
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyResumeReadFmt, fmt.Sprintf("invalid stage %d", saved.Stage)))
		return false
	}
	if saved.Waiting != "" {
		// The host carries a run that waited for a call on with Resume.
		return false
	}
	if saved.Completed || saved.Cancelled || saved.Escalated {
		switch {
		case saved.Completed:
			e.host.SetStatus(workflow.StatusKey, workflow.StatusComplete(marker.ID))
		case saved.Cancelled:
			e.host.SetStatus(workflow.StatusKey, workflow.StatusClosed(marker.ID))
		default:
			if marker.Stage == saved.Stage && saved.SessionID != e.host.SessionID() && e.host.SessionID() != "" {
				if err := e.rebindSession(marker.ID); err != nil {
					e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
					return false
				}
				e.activateStage(marker)
			}
			e.host.SetStatus(workflow.StatusKey, workflow.StatusEscalated(marker.ID))
		}
		return false
	}
	m2 := marker
	m2.Stage = saved.Stage
	same := ev.Reattached && saved.SessionID == e.host.SessionID()
	moving := saved.Outcome != "" || pendingJump(saved)
	if !same && !moving {
		e.host.Notify(spec.LevelInfo, fmt.Sprintf(NotifyResumeRestartFmt, workflow.Stages[m2.Stage].Label, m2.ID))
		// There is no live session to inherit from. The saved model may
		// have been a temporary fallback. NewSession already applies the
		// current pool and any explicit pin.
		if _, err := e.openStage(ctx, m2, resumeState(saved), nil); err != nil {
			e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCouldNotStartFmt, err))
		}
		return false
	}
	if !same {
		if err := e.rebindSession(m2.ID); err != nil {
			e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
			return false
		}
		if marker.Stage != saved.Stage {
			e.host.AppendEntry(workflow.MarkerType, m2)
		}
		if saved.Paused && !pendingJump(saved) {
			e.host.SetStatus(workflow.StatusKey, workflow.StatusPausedAfter(m2.ID, m2.Stage))
			return false
		}
		e.transition(ctx, m2, true)
		return false
	}
	if moving && (!saved.Paused || pendingJump(saved)) {
		e.transition(ctx, m2, true)
		return false
	}
	return ev.Interrupted
}

func (e *Engine) rebindSession(id string) error {
	release, err := e.store.AcquireAdvanceLock(id)
	if err != nil {
		return err
	}
	_, updateErr := e.store.UpdateState(id, func(st *workflow.State) {
		st.SessionID = e.host.SessionID()
	})
	return errors.Join(updateErr, release())
}

// resumeState is what a stage opened again in a new session keeps: all its
// progress, without what only the session that ended could act on.
func resumeState(saved workflow.State) workflow.State {
	saved.Waiting, saved.Outcome, saved.Jump = "", "", nil
	saved.Escalated, saved.FastTripped, saved.FastSent = false, false, false
	saved.FastContext = 0
	return saved
}

// pendingJump says the run left its stage before the move was made.
func pendingJump(saved workflow.State) bool {
	return saved.Jump != nil && workflow.ValidStage(*saved.Jump)
}

func (e *Engine) refusal(marker spec.Marker, tool, problem string) string {
	if !workflow.IsRefusal(problem) {
		return problem
	}
	allowed := workflow.SortedTools(e.host.Active())
	return workflow.RefusalText(problem, workflow.StageName(marker.Stage), allowed, workflow.NextStep(tool, marker.Stage, allowed))
}

func (e *Engine) runRefusal(marker spec.Marker, problem string) string {
	if !workflow.IsRefusal(problem) {
		return problem
	}
	allowed := workflow.SortedTools(e.host.Active())
	return workflow.RefusalText(problem, workflow.StageName(marker.Stage), allowed, workflow.NextRunFiles(marker.ID))
}

func (e *Engine) preExecuteBlock(marker spec.Marker, tool string) *workflow.Block {
	return &workflow.Block{Block: true, Reason: e.refusal(marker, tool, workflow.ErrPreExecuteToolBlocked)}
}

var (
	NativeTools       = []string{"read", "edit", toolloop.WriteToolName, toolloop.BashToolName, toolloop.ListToolName, "grep", "find", toolloop.ReadFileToolName, toolloop.GlobFilesToolName, toolloop.GrepSearchToolName, toolloop.GitInspectToolName, toolloop.ProjectCheckToolName, toolloop.RunScriptToolName}
	ResearchWebTools  = []string{"web_enable", "web_search", "fetch_content", "get_search_content", "source_check", "ollama_web_search", "ollama_web_fetch"}
	ResearchListTools = []string{"grep", "find", toolloop.ListToolName, toolloop.GlobFilesToolName, toolloop.GrepSearchToolName}
)

func ToolSets(desc adapter.Description) (all, active []string) {
	all = slices.Concat(NativeTools, stageAccess.Tools())
	active = slices.Concat(NativeTools, EveryStage)
	for _, spec := range desc.Tools {
		if !slices.Contains(all, spec.Name) {
			all = append(all, spec.Name)
		}
		if spec.DefaultActive == nil || *spec.DefaultActive {
			if !slices.Contains(active, spec.Name) {
				active = append(active, spec.Name)
			}
		}
	}
	for _, name := range ResearchWebTools {
		if !slices.Contains(all, name) {
			all = append(all, name)
		}
	}
	for _, name := range ResearchListTools {
		if !slices.Contains(all, name) {
			all = append(all, name)
		}
	}
	return all, active
}

var exposedToolNames = []string{browser.Name, design.Name, glossarytool.Name, ToolWorkflowControl, ToolWorkflowHandoff, ToolWorkflowRead, ToolWorkflowHandoffRead, ToolWorkflowLs, ToolWorkflowGrep, ToolWorkflowCheck, ToolWorkflowEvidence, ToolMemoryRead, ToolMemoryWrite, ToolGetSymbols, ToolCodeSymbols, ToolCodeDefinition, ToolCodeCallers, ToolCodeCallees, ToolCodeImpact, ToolDiscoverWorkerName, ToolImplementWorkerName, ToolImplementPlanName, ToolRefineWorkerName}

var ownToolNames = []string{browser.Name, design.Name, glossarytool.Name, ToolMemoryRead, ToolMemoryWrite, ToolImplementWorkerName, ToolImplementPlanName, ToolRefineWorkerName, "workflow_handoff", "workflow_control", "workflow_read", ToolWorkflowHandoffRead, "workflow_ls", "workflow_grep", "workflow_check", "workflow_evidence", "get_symbols", "code_symbols", "code_definition", "code_callers", "code_callees", "code_impact", ToolDiscoverWorkerName}

func ownTool(name string) (string, bool) {
	if slices.Contains(exposedToolNames, name) {
		return name, true
	}
	if !strings.HasPrefix(name, "mcp") && !strings.Contains(name, "endmin") {
		return "", false
	}
	for _, tool := range ownToolNames {
		if strings.HasSuffix(name, "_"+tool) {
			return tool, true
		}
	}
	return "", false
}

func CanonicalToolName(name string) string {
	if tool, ok := ownTool(name); ok {
		return tool
	}
	return adapter.NativeToolName(name)
}

func ExposedToolNames() []string {
	return slices.Clone(exposedToolNames)
}

var defaultHandoffOutcomes = []string{"advance", "fast", "done", "blocked"}

var handoffOutcomePhrases = map[string]string{
	"advance": "continue to the next stage",
	"fast":    "Research only: the change is small and concrete; skip Design and Plan and go straight to Execute. Include a ## Plan with files, exact changes and checks",
	"done":    "the run is complete (Research for audit-only tasks, or Execute after review)",
	"blocked": "the approach cannot work; record the evidence so a recovery pass can find another safe approach",
}

func handoffOutcomeDesc(enum []string) string {
	parts := make([]string, 0, len(enum))
	for _, outcome := range enum {
		phrase, ok := handoffOutcomePhrases[outcome]
		if !ok {
			continue
		}
		parts = append(parts, outcome+": "+phrase+".")
	}
	if len(parts) == 0 {
		return ParamHandoffOutcomeDesc
	}
	return strings.Join(parts, " ")
}

const (
	ParamControlStageDesc   = "Target stage for jump."
	ParamControlBriefDesc   = "For jump: when skipping ahead, everything the target stage relies on; when going back, what to change or redo."
	ParamHandoffOutcomeDesc = "advance: continue to the next stage. fast: Research only: the change is small and concrete; skip Design and Plan and go straight to Execute. Include a ## Plan with files, exact changes and checks. done: the run is complete (Research for audit-only tasks, or Execute after review). blocked: the approach cannot work; record the evidence so a recovery pass can find another safe approach."
)

const (
	schemaWorkflowControl     = `{"type":"object","required":["action"],"properties":{"action":{"type":"string","enum":["jump","pause","resume","stop"]},"stage":{"type":"string","enum":["research","design","plan","execute"],"description":%s},"brief":{"type":"string","description":%s}}}`
	schemaWorkflowHandoff     = `{"type":"object","required":["markdown","outcome"],"properties":{"markdown":{"type":"string","minLength":1},"outcome":{"type":"string","enum":%s,"description":%s}}}`
	schemaDiscoverWorker      = `{"type":"object","required":["prompt"],"properties":{"prompt":{"type":"string","minLength":1,"description":%s},"model":{"type":"string","minLength":1,"maxLength":200,"description":%s},"stage":{"type":"string","enum":["discover","review"],"description":%s},"runId":{"type":"string","pattern":"^run-[A-Za-z0-9]{6}$","description":%s},"reviewPaths":{"type":"array","items":{"type":"string","minLength":1,"maxLength":240},"minItems":1,"maxItems":16,"description":%s},"background":{"type":"boolean","description":%s}},"additionalProperties":false}`
	schemaImplementWorker     = `{"type":"object","required":["prompt"],"properties":{"prompt":{"type":"string","minLength":1,"description":%s},"runId":{"type":"string","pattern":"^run-[A-Za-z0-9]{6}$","description":%s}}}`
	schemaImplementPlan       = `{"type":"object","additionalProperties":false,"properties":{"from":{"type":"integer","minimum":1,"description":%s},"notes":{"type":"string","description":%s},"runId":{"type":"string","pattern":"^run-[A-Za-z0-9]{6}$","description":%s}}}`
	schemaRefineWorker        = `{"type":"object","properties":{"focus":{"type":"string","description":%s},"runId":{"type":"string","pattern":"^run-[A-Za-z0-9]{6}$","description":%s}}}`
	schemaWorkflowHandoffRead = `{"type":"object","additionalProperties":false,"properties":{"stage":{"type":"string","enum":["research","design","plan","execute"]},"offset":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1}}}`
	schemaWorkflowRead        = `{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"type":"string","minLength":1},"offset":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1}}}`
	schemaWorkflowLs          = `{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"type":"string","minLength":1}}}`
	schemaWorkflowGrep        = `{"type":"object","additionalProperties":false,"required":["pattern"],"properties":{"pattern":{"type":"string","minLength":1},"path":{"type":"string"}}}`
	schemaCodeSymbols         = `{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string","minLength":1,"maxLength":200},"limit":{"type":"integer","minimum":1,"maximum":100}}}`
	schemaGetSymbols          = `{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"type":"string","minLength":1},"query":{"type":"string"},"kinds":{"type":"array","items":{"type":"string","enum":["func","method","type"]}},"limit":{"type":"integer","minimum":1,"maximum":500}}}`
	schemaCodeSymbol          = `{"type":"object","additionalProperties":false,"required":["symbol"],"properties":{"symbol":{"type":"string","minLength":1,"maxLength":300},"body":{"type":"boolean"}}}`
	schemaCodeGraph           = `{"type":"object","additionalProperties":false,"required":["symbol"],"properties":{"symbol":{"type":"string","minLength":1,"maxLength":300},"depth":{"type":"integer","minimum":1,"maximum":5}}}`
	schemaCodeImpact          = `{"type":"object","additionalProperties":false,"properties":{"files":{"type":"array","items":{"type":"string","minLength":1},"maxItems":50},"symbols":{"type":"array","items":{"type":"string","minLength":1},"maxItems":50},"diff":{"type":"boolean"}}}`
	schemaWorkflowCheck       = `{"type":"object","additionalProperties":false,"properties":{"checks":{"type":"array","items":{"type":"string","minLength":1,"maxLength":80},"maxItems":16},"scope":{"type":"string","enum":["impacted","all"]},"coverage":{"type":"boolean"}}}`
	schemaWorkflowEvidence    = `{"type":"object","additionalProperties":false,"properties":{"id":{"type":"string","minLength":1,"maxLength":80}}}`
)

func jsonString(text string) string {
	raw, err := json.Marshal(text)
	if err != nil {
		return `""`
	}
	return string(raw)
}

func schema(format string, args ...any) json.RawMessage {
	quoted := make([]any, len(args))
	for i, arg := range args {
		switch value := arg.(type) {
		case string:
			quoted[i] = jsonString(value)
		default:
			quoted[i] = value
		}
	}
	return json.RawMessage(fmt.Sprintf(format, quoted...))
}

func inactive() *bool {
	value := false
	return &value
}

// browserSpec is the browser tool as the primary model sees it.
var designSpec = design.ToolSpec()

var browserSpec = browser.New(browser.Deps{}).Tool().ToolSpec

// browserApprover is who agrees to download the browser; nobody without a
// host.
func browserApprover(host spec.Host) browser.Approver {
	if host == nil {
		return nil
	}
	return host
}

func toolSpecs(models spec.ModelConfig) []adapter.ToolSpec {
	return []adapter.ToolSpec{
		{
			Name:        browser.Name,
			Label:       "Use a web browser",
			Description: browserSpec.Description,
			Parameters:  browserSpec.Parameters,
		},
		{
			Name:        design.Name,
			Label:       "Design a logo or drawing",
			Description: designSpec.Description,
			Parameters:  designSpec.Parameters,
		},
		{
			Name:          ToolWorkflowControl,
			Label:         workflow.ToolWorkflowControlLabel,
			Description:   workflow.ToolWorkflowControlDesc,
			DefaultActive: inactive(),
			Parameters: schema(schemaWorkflowControl,
				ParamControlStageDesc, ParamControlBriefDesc,
			),
		},
		{
			Name:          ToolWorkflowHandoff,
			Label:         workflow.ToolWorkflowHandoffLabel,
			Description:   workflow.ToolWorkflowHandoffDesc,
			DefaultActive: inactive(),
			Parameters:    handoffSchema(defaultHandoffOutcomes),
		},
		{
			Name:             ToolDiscoverWorkerName,
			Label:            ToolDiscoverWorkerLabel,
			Description:      workers.DiscoverWorkerDescription(models),
			PromptSnippet:    ToolDiscoverWorkerSnippet,
			PromptGuidelines: []string{ToolDiscoverWorkerGuidelines, ToolDiscoverWorkerGuideline2, ToolDiscoverWorkerGuideline3},
			Parameters: schema(schemaDiscoverWorker,
				ParamDiscoverPromptDesc, workers.DiscoverModelParamDesc(models), ParamDiscoverStageDesc,
				ParamDiscoverRunIDDesc, ParamDiscoverReviewPathsDesc, ParamDiscoverBackgroundDesc,
			),
			// It never changes the working tree, so scouts and reviews may
			// overlap each other and the caller's own reads.
			ExecutionMode: adapter.ExecutionParallel,
		},
		{
			Name:          ToolImplementWorkerName,
			Label:         ToolImplementWorkerLabel,
			Description:   ToolImplementWorkerDescription,
			PromptSnippet: ToolImplementWorkerSnippet,
			DefaultActive: inactive(),
			Parameters:    schema(schemaImplementWorker, ParamImplementPromptDesc, ParamImplementRunIDDesc),
		},
		{
			Name:          ToolImplementPlanName,
			Label:         ToolImplementPlanLabel,
			Description:   fmt.Sprintf(ToolImplementPlanDescriptionFmt, maxStepResumes),
			PromptSnippet: ToolImplementPlanSnippet,
			DefaultActive: inactive(),
			Parameters:    schema(schemaImplementPlan, ParamPlanFromDesc, ParamPlanNotesDesc, ParamImplementRunIDDesc),
		},
		{
			Name:          ToolRefineWorkerName,
			Label:         ToolRefineWorkerLabel,
			Description:   ToolRefineWorkerDescription,
			PromptSnippet: ToolRefineWorkerSnippet,
			DefaultActive: inactive(),
			Parameters:    schema(schemaRefineWorker, ParamRefineFocusDesc, ParamImplementRunIDDesc),
		},
		{
			Name:          ToolWorkflowRead,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         ToolWorkflowReadLabel,
			Description:   ToolWorkflowReadDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaWorkflowRead),
		},
		{
			Name:          ToolWorkflowHandoffRead,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         ToolWorkflowHandoffReadLabel,
			Description:   ToolWorkflowHandoffReadDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaWorkflowHandoffRead),
		},
		{
			Name:          ToolWorkflowLs,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         ToolWorkflowLsLabel,
			Description:   ToolWorkflowLsDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaWorkflowLs),
		},
		{
			Name:          ToolWorkflowGrep,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         ToolWorkflowGrepLabel,
			Description:   ToolWorkflowGrepDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaWorkflowGrep),
		},
		{
			Name:          ToolWorkflowCheck,
			Label:         ToolWorkflowCheckLabel,
			Description:   ToolWorkflowCheckDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaWorkflowCheck),
		},
		{
			Name:          ToolWorkflowEvidence,
			Label:         ToolWorkflowEvidenceLabel,
			Description:   ToolWorkflowEvidenceDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaWorkflowEvidence),
		},
		glossarytool.Spec(),
		{
			Name:          ToolMemoryRead,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         memorytool.ReadLabel,
			Description:   memorytool.ReadDesc,
			Parameters:    json.RawMessage(memorytool.ReadSchema),
		},
		{
			Name:        ToolMemoryWrite,
			Label:       memorytool.WriteLabel,
			Description: memorytool.WriteDesc,
			Parameters:  json.RawMessage(memorytool.WriteSchema),
		},
		{
			Name:          ToolGetSymbols,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         ToolGetSymbolsLabel,
			Description:   ToolGetSymbolsDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaGetSymbols),
		},
		{
			Name:          ToolCodeSymbols,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         ToolCodeSymbolsLabel,
			Description:   ToolCodeSymbolsDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaCodeSymbols),
		},
		{
			Name:          ToolCodeDefinition,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         ToolCodeDefinitionLabel,
			Description:   ToolCodeDefinitionDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaCodeSymbol),
		},
		{
			Name:          ToolCodeCallers,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         ToolCodeCallersLabel,
			Description:   ToolCodeCallersDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaCodeGraph),
		},
		{
			Name:          ToolCodeCallees,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         ToolCodeCalleesLabel,
			Description:   ToolCodeCalleesDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaCodeGraph),
		},
		{
			Name:          ToolCodeImpact,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         ToolCodeImpactLabel,
			Description:   ToolCodeImpactDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaCodeImpact),
		},
	}
}

func commandSpecs() []adapter.CommandSpec {
	return []adapter.CommandSpec{
		{Name: CmdWorkflow, Description: workflow.CmdWorkflowDesc},
		{Name: CmdWorkflowBegin, Description: workflow.CmdWorkflowBeginDesc},
		{Name: CmdWorkflowNext, Description: workflow.CmdWorkflowNextDesc},
		worker.LogsCommandSpec,
	}
}

const (
	scopeCalls       = 40
	scopeCallChars   = 200
	scopeDriftLimit  = 2
	scopeTurnTimeout = 60 * time.Second
	scopeFallback    = 4
	// slowScopeFactor is how much rarer a check by a slow model is.
	slowScopeFactor = 4
	scopeCallIDs    = 32
)

// EventScopeDrift is a check that found the agent off its stage's work.
const EventScopeDrift = "scope_drift"

// What a scope drift led to: a steer back to the stage, or, enforced after
// repeated drifts, the stage sent back for revision.
const (
	ScopeDriftSteered = "steered"
	ScopeDriftRevised = "revised"
)

type ScopeDriftData struct {
	Stage  string `json:"stage"`
	Mode   string `json:"mode"`
	Reason string `json:"reason"`
}

type scopeTurnState struct {
	stage              int
	calls              []string
	serial, lastChange uint64
	ids                []string
	last               string
	turns              int
	pending            int
	fallback           int
	seen               bool
	due                bool
	drifts             int
}

func (e *Engine) scopeTurnBlock(ctx context.Context, marker spec.Marker, ev adapter.ToolCallEvent) *workflow.Block {
	cfg := e.cfg.ModelConfig().ScopeConfig()
	if e.cfg.ScopeTurn == nil || cfg.Mode == spec.ScopeOff || fastBreakerAllowed(ev.ToolName) {
		return nil
	}
	slow := false
	if checker, ok := e.cfg.ScopeTurn.(interface{ Slow() bool }); ok {
		slow = checker.Slow()
	}
	every := cfg.EveryTurns
	if slow {
		every = max(every, 1) * slowScopeFactor
	}
	batch, due := e.recordScopeCall(marker, ev, every)
	if !due || e.handedOff(marker) {
		return nil
	}
	contract, err := e.store.ReadFile(e.store.ContractPath(marker.Stage))
	if err != nil || strings.TrimSpace(string(contract)) == "" {
		return nil
	}
	label := workflow.Stages[marker.Stage].Label
	if slow {
		e.checkScopeLater(ctx, marker.ID, label, workflow.Stages[marker.Stage].Name, string(contract), batch)
		return nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, scopeTurnTimeout)
	defer cancel()
	inScope, reason, err := e.cfg.ScopeTurn.Turn(checkCtx, workflow.Stages[marker.Stage].Name, string(contract), batch.summary)
	if err != nil || reason == classifier.ScopeVerdictReasonUnavailable || checkCtx.Err() != nil {
		return nil
	}
	if !e.finishScopeBatch(marker, batch) {
		return nil
	}
	if inScope {
		e.resetScopeDrift(marker)
		return nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "the agent left the stage work"
	}
	steer := fmt.Sprintf(workflow.ErrScopeDriftFmt, label, reason)
	if e.judgedScopeDrift(marker) {
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(workflow.NotifyScopeDriftFmt, label, reason))
	}
	if !e.recordScopeDrift(marker, cfg.Mode) {
		e.emit(EventScopeDrift, ScopeDriftData{Stage: stageName(marker.Stage), Mode: ScopeDriftSteered, Reason: reason})
		e.host.SendUserMessage(steer, spec.SendOpts{DeliverAs: DeliverAsSteer})
		return nil
	}
	e.emit(EventScopeDrift, ScopeDriftData{Stage: stageName(marker.Stage), Mode: ScopeDriftRevised, Reason: reason})
	if err := e.reviseStage(marker, reason); err != nil {
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
	}
	return &workflow.Block{Block: true, Reason: steer}
}

// checkScopeLater checks the recent work beside it, one check at a time, and
// tells the agent when it drifted. It is for models too slow to wait for.
func (e *Engine) checkScopeLater(ctx context.Context, id, label, stage, contract string, batch scopeBatch) {
	if !e.scopeBusy.CompareAndSwap(false, true) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*scopeTurnTimeout)
	e.stopScope.Store(&cancel)
	e.scopeChecks.Go(func() {
		defer e.scopeBusy.Store(false)
		defer cancel()
		inScope, reason, err := e.cfg.ScopeTurn.Turn(ctx, stage, contract, batch.summary)
		if err != nil || reason == classifier.ScopeVerdictReasonUnavailable || ctx.Err() != nil {
			return
		}
		// The stage may be over by now; what was said about it is then moot.
		marker, live := e.liveMarker()
		if !live || marker.ID != id || workflow.Stages[marker.Stage].Name != stage || e.handedOff(marker) || !e.finishScopeBatch(marker, batch) {
			return
		}
		if inScope {
			e.resetScopeDrift(marker)
			return
		}
		reason = cmp.Or(strings.TrimSpace(reason), "the agent left the stage work")
		if e.judgedScopeDrift(marker) {
			e.host.Notify(spec.LevelWarning, fmt.Sprintf(workflow.NotifyScopeDriftFmt, label, reason))
		}
		e.recordScopeDrift(marker, spec.ScopeWarn)
		e.emit(EventScopeDrift, ScopeDriftData{Stage: stage, Mode: ScopeDriftSteered, Reason: reason})
		e.host.SendUserMessage(fmt.Sprintf(workflow.ErrScopeDriftFmt, label, reason), spec.SendOpts{DeliverAs: DeliverAsSteer})
	})
}

// handedOff reports whether the stage's handoff is saved. Steering it then
// only starts turns that keep it from settling, so its outcome never applies.
func (e *Engine) handedOff(marker spec.Marker) bool {
	saved, err := e.store.ReadState(marker.ID)
	return err == nil && saved.Stage == marker.Stage && saved.Outcome != ""
}

type scopeBatch struct {
	state   *scopeTurnState
	through uint64
	summary string
}

// Retire only calls covered by a verdict. A slow check may finish after
// later edits, or even after a restart of the same stage.
func (e *Engine) finishScopeBatch(marker spec.Marker, batch scopeBatch) bool {
	e.scopeMu.Lock()
	defer e.scopeMu.Unlock()
	st := e.scopeTurns[marker.ID]
	if st != batch.state {
		return false
	}
	keep := min(len(st.calls), int(st.serial-batch.through))
	st.calls = slices.Delete(st.calls, 0, len(st.calls)-keep)
	return true
}

// The access gate treats all bash calls as potentially mutating. For
// drift alone, omit inspections the shell checker can prove read-only.
func scopeChange(ev adapter.ToolCallEvent) bool {
	if ev.ToolName == "bash" {
		if cmd, _ := ev.Input["command"].(string); cmd != "" && shell.ReadOnly(shell.Sh, cmd) == nil {
			return false
		}
	}
	return changes(ev)
}

func (e *Engine) recordScopeCall(marker spec.Marker, ev adapter.ToolCallEvent, every int) (scopeBatch, bool) {
	entry := scopeCallEntry(ev)
	changed := scopeChange(ev)
	e.scopeMu.Lock()
	defer e.scopeMu.Unlock()
	st := e.scopeState(marker)
	if ev.ID != "" {
		if slices.Contains(st.ids, ev.ID) {
			return scopeBatch{}, false
		}
		if len(st.ids) == scopeCallIDs {
			st.ids = slices.Delete(st.ids, 0, 1)
		}
		st.ids = append(st.ids, ev.ID)
	} else if entry == st.last {
		return scopeBatch{}, false
	}
	st.last = entry
	if len(st.calls) == scopeCalls {
		st.calls = slices.Delete(st.calls, 0, 1)
	}
	st.calls = append(st.calls, entry)
	st.serial++
	if changed {
		st.lastChange = st.serial
	}
	st.pending++
	if !st.seen {
		st.fallback++
		if st.fallback >= scopeFallback {
			st.fallback = 0
			st.advanceTurn(every)
		}
	}
	if !st.due {
		return scopeBatch{}, false
	}
	st.due = false
	if st.serial-st.lastChange >= uint64(len(st.calls)) {
		return scopeBatch{}, false
	}
	return scopeBatch{state: st, through: st.serial, summary: strings.Join(st.calls, "\n")}, true
}

func (e *Engine) scopeTurnUsage(marker spec.Marker) {
	cfg := e.cfg.ModelConfig().ScopeConfig()
	if e.cfg.ScopeTurn == nil || cfg.Mode == spec.ScopeOff {
		return
	}
	e.scopeMu.Lock()
	defer e.scopeMu.Unlock()
	st := e.scopeState(marker)
	st.seen = true
	st.fallback = 0
	if st.pending == 0 {
		return
	}
	st.pending = 0
	st.advanceTurn(cfg.EveryTurns)
}

func (st *scopeTurnState) advanceTurn(every int) {
	st.turns++
	if st.turns < max(every, 1) {
		return
	}
	st.turns = 0
	st.due = true
}

// Warn the user once per streak and steer the agent on every drift.
func (e *Engine) judgedScopeDrift(marker spec.Marker) bool {
	e.scopeMu.Lock()
	defer e.scopeMu.Unlock()
	return e.scopeState(marker).drifts == 0
}

func (e *Engine) resetScopeDrift(marker spec.Marker) {
	e.scopeMu.Lock()
	defer e.scopeMu.Unlock()
	e.scopeState(marker).drifts = 0
}

func (e *Engine) recordScopeDrift(marker spec.Marker, mode string) bool {
	e.scopeMu.Lock()
	defer e.scopeMu.Unlock()
	st := e.scopeState(marker)
	st.drifts++
	if mode != spec.ScopeEnforce || st.drifts < scopeDriftLimit {
		return false
	}
	st.drifts = 0
	return true
}

func (e *Engine) scopeState(marker spec.Marker) *scopeTurnState {
	if e.scopeTurns == nil {
		e.scopeTurns = map[string]*scopeTurnState{}
	}
	st := e.scopeTurns[marker.ID]
	if st == nil || st.stage != marker.Stage {
		st = &scopeTurnState{stage: marker.Stage}
		e.scopeTurns[marker.ID] = st
	}
	return st
}

func scopeCallEntry(ev adapter.ToolCallEvent) string {
	if len(ev.Input) == 0 {
		return ev.ToolName
	}
	data, err := json.Marshal(ev.Input)
	if err != nil {
		return ev.ToolName
	}
	// Call inputs can include whole files. Copy only the prefix used by
	// the classifier, without decoding the rest into a rune slice.
	left := scopeCallChars - utf8.RuneCountInString(ev.ToolName) - 1
	n := 0
	for n < len(data) && left > 0 {
		_, width := utf8.DecodeRune(data[n:])
		n += width
		left--
	}
	return ev.ToolName + " " + string(data[:n])
}

type FastBreakerData = fastbreaker.FastBreakerData

const (
	EventFastBreaker         = fastbreaker.EventFastBreaker
	FastBookkeepingFailedFmt = fastbreaker.FastBookkeepingFailedFmt
)

func (e *Engine) OnUsage(ctx context.Context, ev adapter.UsageEvent) {
	marker, live := e.liveMarker()
	if !live {
		return
	}
	e.scopeTurnUsage(marker)
	e.fast.OnUsage(ctx, marker, ev)
}

func fastBreakerControl(tool string) bool {
	switch tool {
	case ToolWorkflowControl:
		return true
	}
	return false
}

func fastBreakerAllowed(tool string) bool {
	switch tool {
	case ToolWorkflowHandoff, ToolWorkflowControl:
		return true
	}
	return false
}

type gate struct {
	e      *Engine
	marker spec.Marker
}

var (
	research  = access.In(workflow.StageResearch)
	executing = access.In(workflow.StageExecute)
)

var EveryStage = []string{guidance.ReadSkillName, workflow.AskUserTool, workflow.TodoTool, workflow.ReadMoreTool}

var stageAccess = access.Must(access.Rule[gate]{In: executing, Changes: access.Always},
	access.Rule[gate]{In: access.Every, Tools: []string{"read", "read_file"}, Check: checkRead},
	access.Rule[gate]{In: research | executing, Tools: []string{ToolDiscoverWorkerName}, Check: checkScout, Elsewhere: workflow.ErrWorkerResearchOnly},
	access.Rule[gate]{In: access.Every, Tools: ResearchListTools, Check: checkList},
	access.Rule[gate]{In: research | executing, Tools: ResearchWebTools},
	access.Rule[gate]{In: access.Every, Tools: []string{toolloop.GitInspectToolName}},
	access.Rule[gate]{In: executing, Tools: []string{ToolImplementWorkerName, ToolRefineWorkerName}, Check: checkImplementer, Elsewhere: workflow.ErrImplementWorkerStage, Changes: access.Always, Leaves: executing},
	access.Rule[gate]{In: executing, Tools: []string{ToolImplementPlanName}, Check: checkPlanRun, Elsewhere: ErrImplementPlanStage, Changes: access.Always, Leaves: executing},
	access.Rule[gate]{In: executing, Tools: []string{"edit", toolloop.WriteToolName, "apply_patch"}, Check: checkWrite, Changes: access.Always, Leaves: executing},
	access.Rule[gate]{In: executing, Tools: []string{"bash", toolloop.BackgroundToolName, toolloop.ProjectCheckToolName}, Changes: access.Always},
	access.Rule[gate]{In: access.Every, Tools: []string{design.Name}, Check: onlyExecuteChanges(writesDesign, workflow.ErrPreExecuteToolBlocked), Changes: writesDesign, Leaves: executing},
	access.Rule[gate]{In: access.Every, Tools: []string{glossarytool.Name}, Check: onlyExecuteChanges(glossarytool.Changes, "terms change in the Execute stage: preview works here, so plan the change and make it there"), Changes: glossarytool.Changes, Leaves: executing},
	access.Rule[gate]{In: access.Every, Tools: []string{toolloop.RunScriptToolName}, Check: onlyExecuteChanges(runScriptWrites, toolloop.RunScriptToolName+" with write=true is only allowed in the Execute stage; run read-only here or move writes to Execute"), Changes: runScriptWrites, Leaves: executing},
	access.Rule[gate]{In: access.Every, Tools: append(append([]string{
		ToolWorkflowRead, ToolWorkflowHandoffRead, ToolWorkflowLs, ToolWorkflowGrep, ToolMemoryRead, ToolMemoryWrite, browser.Name,
	}, codeTools...), append(EveryStage, ToolWorkflowCheck, ToolWorkflowEvidence, ToolWorkflowHandoff, ToolWorkflowControl)...)},
)

func changes(ev adapter.ToolCallEvent) bool {
	return stageAccess.Changes(access.Call{Tool: ev.ToolName, Input: ev.Input})
}

func StageTools(stage int) []string { return stageAccess.Offers(stage) }

func (e *Engine) decide(ctx context.Context, marker spec.Marker, ev adapter.ToolCallEvent) (*workflow.Block, map[string]any) {
	d := stageAccess.Decide(ctx, gate{e: e, marker: marker}, access.Call{Stage: marker.Stage, Tool: ev.ToolName, Input: ev.Input})
	switch {
	case d.OK():
		return nil, d.Input
	case d.Refused == "" || d.Refused == workflow.ErrPreExecuteToolBlocked:
		return e.preExecuteBlock(marker, ev.ToolName), nil
	case workflow.IsRefusal(d.Refused):
		return &workflow.Block{Block: true, Reason: e.refusal(marker, ev.ToolName, d.Refused)}, nil
	}
	return &workflow.Block{Block: true, Reason: d.Refused}, nil
}

func onlyExecuteChanges(changes func(map[string]any) bool, why string) access.Check[gate] {
	return func(_ context.Context, _ gate, call access.Call) (string, map[string]any) {
		if call.Stage != workflow.StageExecute && changes(call.Input) {
			return why, nil
		}
		return "", nil
	}
}

func runScriptWrites(input map[string]any) bool {
	write, _ := input["write"].(bool)
	return write
}

func path(input map[string]any) (string, bool) {
	value, given := input["path"]
	if !given {
		return "", true
	}
	text, ok := value.(string)
	return text, ok
}

func checkRead(_ context.Context, g gate, call access.Call) (string, map[string]any) {
	if call.Stage == workflow.StageExecute {
		return "", nil
	}
	target, ok := path(call.Input)
	if !ok {
		return workflow.ErrPreExecuteToolBlocked, nil
	}
	return g.e.store.StageReadProblem(g.e.host.Cwd(), g.marker, target), nil
}

func checkList(_ context.Context, g gate, call access.Call) (string, map[string]any) {
	if call.Stage == workflow.StageExecute {
		return "", nil
	}
	target, ok := path(call.Input)
	if !ok {
		return workflow.ErrPreExecuteToolBlocked, nil
	}
	if call.Stage == workflow.StageResearch {
		return g.e.store.StageListProblem(g.e.host.Cwd(), g.marker, call.Tool, target), nil
	}
	return g.e.store.StageReadProblem(g.e.host.Cwd(), g.marker, target), nil
}

func checkScout(_ context.Context, g gate, call access.Call) (string, map[string]any) {
	block, input := bindStageWorker(g.marker, call.Input)
	if block != nil {
		return block.Reason, nil
	}
	if call.Stage == workflow.StageResearch {
		return g.e.reserveScoutCall(g.marker.ID), input
	}
	return "", input
}

func checkImplementer(_ context.Context, g gate, call access.Call) (string, map[string]any) {
	reserve := g.e.reserveImplementCall
	if call.Tool == ToolRefineWorkerName {
		reserve = g.e.reserveRefineCall
	}
	if reason := reserve(g.marker.ID); reason != "" {
		return reason, nil
	}
	input := cloneInput(call.Input)
	input["runId"] = g.marker.ID
	return "", input
}

func checkPlanRun(_ context.Context, g gate, call access.Call) (string, map[string]any) {
	input := cloneInput(call.Input)
	input["runId"] = g.marker.ID
	return "", input
}

func checkWrite(_ context.Context, g gate, call access.Call) (string, map[string]any) {
	target := ""
	text, ok := call.Input["path"].(string)
	if !ok {
		text, ok = call.Input["file_path"].(string)
	}
	if ok {
		target = workflow.ResolveInput(g.e.host.Cwd(), strings.TrimPrefix(text, "@"))
	}
	if strings.HasPrefix(target, g.e.store.RunDir(g.marker.ID)+"/") {
		return "", nil
	}
	return workflow.ErrExecuteDirectWrite, nil
}
