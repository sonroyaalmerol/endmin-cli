package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"go.opentelemetry.io/otel/trace"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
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
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/access"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/frontend"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/browser"
	codegraphtools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"
	glossarytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/glossary"
	memorytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/repeat"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/results"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/evidence"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/fastbreaker"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/inspect"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/rules"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/scope"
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
	Repeats   *repeat.Guard
	Events    func(kind string, data any)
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
	Metrics        metrics.Recorder
	TracerProvider trace.TracerProvider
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

// Rewriter has a reviewer rewrite passages under rules, keeping only what
// check lets through.
type Rewriter interface {
	Rewrite(ctx context.Context, rules prompt.Text, texts, notes []string, check func(old, rewritten string) error, unchanged func(error) bool) ([]string, error)
}

type ScopeTurn interface {
	Turn(ctx context.Context, stage, contract, summary string) (bool, string, error)
}

// Engine runs the session of a coding run: the stage engine with the workers,
// tools and safeguards of the workflow.
type Engine struct {
	*engine.Engine
	host spec.Host
	// browser is the session's web browser, for the primary model and the
	// implementer.
	browser *browser.Browser
	// studio is the primary model's design tool; an implementer has its own.
	studio   *design.Studio
	semantic codegraphtools.Semantic
	// look is whether the primary model has looked at the UI the implementer
	// changed.
	look     *frontend.Look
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

	mu           sync.Mutex
	plansChecked map[string]bool // by run, see frontendGate
	scope        *scope.Tracker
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
		Config:   WorkerConfig{AgentDir: agentDir, Confined: confines(cfg.Setting), Ask: asker(host), Models: cfg.Models, Secrets: cfg.Secrets, ToModel: cfg.ToModel, AgentLoop: cfg.AgentLoop, Watch: cfg.Watch, Browser: web, Look: look, Env: cfg.Env, Registry: cfg.Registry, Memory: cfg.Memory, Metrics: cfg.Metrics, TracerProvider: cfg.TracerProvider},
		Agy:      NewAgyCatalog(runner),
		Monitor:  worker.NewMonitor(host, agentDir).Guided(cfg.Guide, Name).Guarded(cfg.Repeats),
		Registry: cfg.Registry,
		Memory:   cfg.Memory,
	}
	e := &Engine{
		host:     host,
		semantic: inspect.NewSemantic(cfg.Env, cfg.Watch, asker(host)),
		browser:  web,
		studio:   design.New(design.Deps{Root: projectRoot(host), Renderer: web, Watch: cfg.Watch, Teach: true}),
		look:     look,
		runner:   runner,
		cfg:      cfg,
		agentDir: agentDir,
		store:    deps.Store,
		discover: NewDiscoverWorker(deps),
		impl:     NewImplementWorker(deps),
		ledger:   failover.NewLedger(nil),
	}
	e.Engine = engine.New(engine.Config{
		Name: Name, Title: workflow.CodingManifest.Document.Title, Flow: workflow.Coding, Host: host, Store: deps.Store,
		Models: cfg.Models, Memory: cfg.Memory, Tools: StageTools, Events: e.emit, Finish: cfg.Finish, Hooks: safeguards{e: e},
	})
	e.discover.treeKey = func(ctx context.Context, runID, diff string) string {
		return e.treeKey(ctx, runID, []string{diff})
	}
	e.verify = e.reviewHandoff
	e.evidence = evidence.New(evidence.Config{
		Store:            deps.Store,
		AgentDir:         agentDir,
		Env:              cfg.Env,
		Emit:             e.Emit,
		EvidenceConfig:   func() spec.EvidenceConfig { return cfg.ModelConfig().EvidenceConfig() },
		LiveMarker:       e.LiveMarker,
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
	e.impl.SemanticTools = semanticTools(e.semantic)
	e.impl.PriorFailures = e.evidence.FailedTests
	e.impl.RecordMutation = e.evidence.RecordMutation
	e.impl.RecentEvidence = e.evidence.ReviewEvidenceFor
	e.scope = scope.New(scope.Config{
		Settings:   func() spec.ScopeConfig { return cfg.ModelConfig().ScopeConfig() },
		Judge:      cfg.ScopeTurn,
		Store:      deps.Store,
		Allowed:    fastBreakerAllowed,
		Changes:    changes,
		LiveMarker: e.LiveMarker,
		Emit:       e.Emit,
		Notify:     func(level, msg string) { e.host.Notify(level, msg) },
		Steer:      func(msg string) { e.host.SendUserMessage(msg, spec.SendOpts{DeliverAs: DeliverAsSteer}) },
		Revise: func(marker spec.Marker, reason string) {
			if err := e.ReviseStage(marker, reason); err != nil {
				e.host.Notify(spec.LevelWarning, fmt.Sprintf(engine.NotifyCannotAdvanceFmt, err))
			}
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
		Emit:         e.Emit,
		Notify:       func(level, msg string) { e.host.Notify(level, msg) },
		LiveMarker:   e.LiveMarker,
		Jump:         e.JumpTo,
		SessionID:    func() string { return e.host.SessionID() },
		Idle:         func() bool { return e.host.IsIdle() },
		Transition:   e.EmitTransition,
		HandoffReady: e.SetHandoffReady,
		TakeReady:    e.TakeHandoffReady,
		SendAuto:     func() { e.host.SendUserMessage(engine.NextAuto, spec.SendOpts{ExpandTemplates: true}) },
		Control:      fastBreakerControl,
		Allowed:      fastBreakerAllowed,
		StageName:    stageName,
		GraphOptions: e.codeGraphOptions,
		FailedChecks: e.evidence.NewFailures,
		Findings:     func(st workflow.State) int { return len(st.Trails[trailFindings]) },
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
	marker, live := e.LiveMarker()
	if !live {
		return desc
	}
	desc.Tools = slices.Clone(desc.Tools)
	for i, spec := range desc.Tools {
		if spec.Name != ToolWorkflowHandoff {
			continue
		}
		desc.Tools[i].Parameters = engine.HandoffSchema(workflow.Coding, marker.Stage)
	}
	return desc
}

func (e *Engine) Execute(ctx context.Context, tool, callID string, params json.RawMessage, onUpdate adapter.Update) (adapter.ToolResult, error) {
	if res, own, err := e.Engine.Execute(ctx, tool, params, onUpdate); own {
		return res, err
	}
	switch tool {
	case ToolWorkflowCheck:
		result, err := e.workflowCheck(ctx, params)
		if marker, ok := e.LiveMarker(); ok && err == nil && marker.Stage == workflow.StageExecute {
			result.Text += rules.Open(rules.CheckFmt, e.impl.Rules().Findings(ctx, marker.ID))
		}
		return result, err
	case ToolWorkflowDelta:
		return e.workflowDelta(ctx, params)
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
	case memorytool.HandoffName, memorytool.ReadName, memorytool.DiffName, memorytool.CommitName, memorytool.StateName, memorytool.RecallName:
		text, err := e.memorySession().Call(ctx, tool, params)
		return adapter.ToolResult{Text: text}, err
	case ToolGetSymbols, ToolCodeSymbols, ToolCodeDefinition, ToolCodeCallers, ToolCodeCallees, ToolCodeImpact, ToolCodeDependency, ToolCodeLeftovers:
		return e.codeTool(ctx, tool, params)
	case ToolCodeReferences, ToolCodeImplementations, ToolCodeDiagnostics, ToolCodeRename:
		return e.semanticTool(ctx, tool, params)
	case ToolDiscoverWorkerName:
		var p DiscoverParams
		if err := json.Unmarshal(params, &p); err != nil {
			return adapter.ToolResult{}, err
		}
		if reviewWorkerCall(p) {
			p.Evidence = e.reviewEvidenceFor(ctx, p.RunID)
		}
		res, err := e.discover.Execute(ctx, p, onUpdate)
		e.recordScoutResult(p.RunID, res, err)
		return res, err
	case ToolImplementWorkerName:
		var p ImplementParams
		if err := json.Unmarshal(params, &p); err != nil {
			return adapter.ToolResult{}, err
		}
		if p.RunID == "" {
			if marker, live := e.LiveMarker(); live {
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
			if marker, live := e.LiveMarker(); live {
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
			if marker, live := e.LiveMarker(); live {
				p.RunID = marker.ID
			}
		}
		left := e.leftovers(ctx, p.RunID)
		if lines, small := e.smallChange(ctx, p.RunID); small && left == "" {
			return adapter.ToolResult{Text: fmt.Sprintf(RefineSkippedFmt, lines)}, nil
		}
		if left != "" {
			p.Focus = strings.TrimSpace(p.Focus + "\n\n" + fmt.Sprintf(RefineLeftoversFmt, left))
		}
		assignment := RefineInstructions + "\n" + p.Focus
		pass, err := e.startPass(ctx, p.RunID, assignment)
		if err != nil {
			return adapter.ToolResult{}, err
		}
		res, err := e.impl.Refine(ctx, p, onUpdate)
		changed, err := e.finishPass(ctx, p.RunID, pass, &res, err)
		if err == nil && !res.IsError {
			err = e.reviewPass(ctx, p.RunID, assignment, changed, &res, onUpdate)
			res.Text += passChanged(changed) + e.builtLeft(ctx, changed)
		}
		e.recordImplementResult(ctx, p.RunID, assignment, changed, res, err, passRefine)
		return res, err
	}
	return adapter.ToolResult{}, fmt.Errorf(ErrUnknownToolFmt, tool)
}

func (e *Engine) emit(kind string, data any) {
	if e.cfg.Events != nil {
		e.cfg.Events(kind, data)
	}
}

func (e *Engine) memorySession() memorytool.Session {
	session := memorytool.Session{Store: e.cfg.Memory, Root: memorytool.GlossaryRoot(projectRoot(e.host)), Handoffs: e.store.Artifacts()}
	if marker, live := e.LiveMarker(); live {
		session.RunID, session.Stage = marker.ID, marker.Stage
	}
	return session
}

func (e *Engine) RunCommand(ctx context.Context, name, args string) error {
	if own, err := e.Engine.RunCommand(ctx, name, args); own {
		return err
	}
	if name == worker.LogsCommand {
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
	pass, err := e.startPass(ctx, p.RunID, p.Prompt)
	if err != nil {
		return adapter.ToolResult{}, nil, err
	}
	res, err := e.impl.Execute(ctx, p, onUpdate)
	changed, err := e.finishPass(ctx, p.RunID, pass, &res, err)
	if err == nil && baseline != nil {
		res.Text += fmt.Sprintf(baselineFailedFmt, baseline)
	}
	if err == nil && p.RunID != "" {
		res.Text += e.checkPlanned(ctx, p.RunID)
	}
	if err == nil && !res.IsError {
		err = e.reviewPass(ctx, p.RunID, p.Prompt, changed, &res, onUpdate)
		res.Text += passChanged(changed) + e.builtLeft(ctx, changed)
	}
	if calls, ok := e.recordImplementResult(ctx, p.RunID, p.Prompt, changed, res, err, passImplement); ok && err == nil {
		res.Text += fmt.Sprintf(workflow.ImplementBudgetFmt, calls)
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

func (e *Engine) preExecuteBlock(marker spec.Marker, tool string) *workflow.Block {
	allowed := workflow.SortedTools(e.host.Active())
	reason := workflow.RefusalText(workflow.ErrPreExecuteToolBlocked, workflow.StageName(marker.Stage), allowed, workflow.NextStep(workflow.Coding, tool, marker.Stage, allowed))
	return &workflow.Block{Block: true, Reason: reason}
}

var (
	NativeTools       = []string{"read", "edit", toolloop.WriteToolName, toolloop.EditFileToolName, toolloop.RunProgramToolName, toolloop.BackgroundToolName, toolloop.ListToolName, "grep", "find", toolloop.ReadFileToolName, toolloop.GlobFilesToolName, toolloop.GrepSearchToolName, toolloop.GitInspectToolName, toolloop.ProjectCheckToolName, toolloop.RunScriptToolName, toolloop.WaitUntilToolName}
	ResearchWebTools  = []string{toolloop.WebSearchToolName, toolloop.WebFetchToolName}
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

var exposedToolNames = []string{browser.Name, design.Name, glossarytool.Name, ToolWorkflowControl, ToolWorkflowHandoff, memorytool.HandoffName, ToolWorkflowCheck, ToolWorkflowEvidence, ToolWorkflowDelta, memorytool.ReadName, memorytool.DiffName, memorytool.CommitName, memorytool.StateName, memorytool.RecallName, ToolGetSymbols, ToolCodeSymbols, ToolCodeDefinition, ToolCodeCallers, ToolCodeCallees, ToolCodeImpact, ToolCodeDependency, ToolCodeLeftovers, ToolCodeReferences, ToolCodeImplementations, ToolCodeDiagnostics, ToolCodeRename, ToolDiscoverWorkerName, ToolImplementWorkerName, ToolImplementPlanName, ToolRefineWorkerName}

var ownToolNames = []string{browser.Name, design.Name, glossarytool.Name, memorytool.ReadName, memorytool.DiffName, memorytool.CommitName, memorytool.StateName, memorytool.RecallName, ToolImplementWorkerName, ToolImplementPlanName, ToolRefineWorkerName, "workflow_handoff", "workflow_control", memorytool.HandoffName, "workflow_check", "workflow_evidence", ToolWorkflowDelta, "get_symbols", "code_symbols", "code_definition", "code_callers", "code_callees", "code_impact", ToolCodeDependency, ToolCodeLeftovers, ToolCodeReferences, ToolCodeImplementations, ToolCodeDiagnostics, ToolCodeRename, ToolDiscoverWorkerName}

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

const (
	schemaDiscoverWorker   = `{"type":"object","required":["prompt"],"properties":{"prompt":{"type":"string","minLength":1,"description":%s},"model":{"type":"string","minLength":1,"maxLength":200,"description":%s},"stage":{"type":"string","enum":["discover","review"],"description":%s},"runId":{"type":"string","pattern":"^run-[A-Za-z0-9]{6}$","description":%s},"reviewPaths":{"type":"array","items":{"type":"string","minLength":1,"maxLength":240},"minItems":1,"maxItems":16,"description":%s},"background":{"type":"boolean","description":%s}},"additionalProperties":false}`
	schemaImplementWorker  = `{"type":"object","required":["prompt"],"properties":{"prompt":{"type":"string","minLength":1,"description":%s},"runId":{"type":"string","pattern":"^run-[A-Za-z0-9]{6}$","description":%s}}}`
	schemaImplementPlan    = `{"type":"object","additionalProperties":false,"properties":{"from":{"type":"integer","minimum":1,"description":%s},"notes":{"type":"string","description":%s},"runId":{"type":"string","pattern":"^run-[A-Za-z0-9]{6}$","description":%s}}}`
	schemaRefineWorker     = `{"type":"object","properties":{"focus":{"type":"string","description":%s},"runId":{"type":"string","pattern":"^run-[A-Za-z0-9]{6}$","description":%s}}}`
	schemaWorkflowCheck    = `{"type":"object","additionalProperties":false,"properties":{"checks":{"type":"array","items":{"type":"string","minLength":1,"maxLength":80},"maxItems":16},"scope":{"type":"string","enum":["impacted","all"]},"coverage":{"type":"boolean"}}}`
	schemaWorkflowEvidence = `{"type":"object","additionalProperties":false,"properties":{"id":{"type":"string","minLength":1,"maxLength":80}}}`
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

// browserApprover is who agrees to download the browser; nobody without a
// host.
func browserApprover(host spec.Host) browser.Approver {
	if host == nil {
		return nil
	}
	return host
}

func toolSpecs(models spec.ModelConfig) []adapter.ToolSpec {
	specs := []adapter.ToolSpec{
		{
			Name:        browser.Name,
			Label:       "Use a web browser",
			Description: browser.Description(),
			Parameters:  browser.New(browser.Deps{}).Tool().Parameters,
		},
		{
			Name:        design.Name,
			Label:       "Design a logo or drawing",
			Description: design.Description(),
			Parameters:  design.ToolSpec().Parameters,
			Deferred:    true,
		},
	}
	specs = append(specs, engine.Tools(workflow.Coding, -1)...)
	specs = append(specs, []adapter.ToolSpec{
		{
			Name:        ToolDiscoverWorkerName,
			Label:       ToolDiscoverWorkerLabel,
			Description: workers.DiscoverWorkerDescription(models),
			Prompt:      discoverWorkerPrompt.Text(),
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
			Description:   ToolImplementWorkerDescription.Text(),
			Prompt:        implementWorkerPrompt.Text(),
			DefaultActive: inactive(),
			Parameters:    schema(schemaImplementWorker, ParamImplementPromptDesc, ParamImplementRunIDDesc),
		},
		{
			Name:          ToolImplementPlanName,
			Label:         ToolImplementPlanLabel,
			Description:   ToolImplementPlanDescription.Text(),
			Prompt:        implementPlanPrompt.Text(),
			DefaultActive: inactive(),
			Parameters:    schema(schemaImplementPlan, ParamPlanFromDesc, ParamPlanNotesDesc, ParamImplementRunIDDesc),
		},
		{
			Name:          ToolRefineWorkerName,
			Label:         ToolRefineWorkerLabel,
			Description:   ToolRefineWorkerDescription.Text(),
			Prompt:        refineWorkerPrompt.Text(),
			DefaultActive: inactive(),
			Parameters:    schema(schemaRefineWorker, ParamRefineFocusDesc, ParamImplementRunIDDesc),
		},
		{
			Name:          ToolWorkflowCheck,
			Label:         ToolWorkflowCheckLabel,
			Description:   ToolWorkflowCheckDesc.Text(),
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaWorkflowCheck),
		},
		{
			Name:          ToolWorkflowDelta,
			Label:         ToolWorkflowDeltaLabel,
			Description:   ToolWorkflowDeltaDesc.Text(),
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(inspect.DeltaSchema),
			ExecutionMode: adapter.ExecutionParallel,
		},
		{
			Name:          ToolWorkflowEvidence,
			Label:         ToolWorkflowEvidenceLabel,
			Description:   ToolWorkflowEvidenceDesc.Text(),
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaWorkflowEvidence),
		},
		glossarytool.Spec(),
	}...)
	for _, spec := range memorytool.Specs() {
		if spec.Name == memorytool.HandoffName {
			spec.DefaultActive = inactive()
		}
		specs = append(specs, spec)
	}
	for _, spec := range append(codegraphtools.Specs(), codegraphtools.SemanticSpecs()...) {
		spec.DefaultActive = inactive()
		specs = append(specs, spec)
	}
	for i := range specs {
		specs[i] = adapter.Register(specs[i])
	}
	return specs
}

func commandSpecs() []adapter.CommandSpec {
	return append(engine.Commands(), worker.LogsCommandSpec)
}

const (
	EventScopeDrift = scope.EventScopeDrift
)

type ScopeDriftData = scope.ScopeDriftData

type FastBreakerData = fastbreaker.FastBreakerData

const (
	EventFastBreaker         = fastbreaker.EventFastBreaker
	FastBookkeepingFailedFmt = fastbreaker.FastBookkeepingFailedFmt
)

func (e *Engine) OnUsage(ctx context.Context, ev adapter.UsageEvent) {
	marker, live := e.LiveMarker()
	if !live {
		return
	}
	e.Used(ev)
	e.scope.Usage(marker)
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

var EveryStage = []string{guidance.ReadSkillName, workflow.AskUserTool, workflow.TodoTool, workflow.ReadMoreTool, workflow.ContextInspectTool, results.Search, results.Read}

var stageAccess = access.Must(access.Rule[gate]{In: executing, Changes: access.Always},
	access.Rule[gate]{In: access.Every, Tools: []string{"read", "read_file"}, Check: checkRead},
	access.Rule[gate]{In: research | executing, Tools: []string{ToolDiscoverWorkerName}, Check: checkScout, Elsewhere: workflow.ErrWorkerResearchOnly},
	access.Rule[gate]{In: access.Every, Tools: ResearchListTools, Check: checkList},
	access.Rule[gate]{In: research | executing, Tools: ResearchWebTools},
	access.Rule[gate]{In: access.Every, Tools: []string{toolloop.GitInspectToolName, toolloop.WaitUntilToolName}},
	access.Rule[gate]{In: executing, Tools: []string{ToolImplementWorkerName, ToolRefineWorkerName}, Check: checkImplementer, Elsewhere: workflow.ErrImplementWorkerStage, Changes: access.Always, Leaves: executing},
	access.Rule[gate]{In: executing, Tools: []string{ToolImplementPlanName}, Check: checkPlanRun, Elsewhere: ErrImplementPlanStage, Changes: access.Always, Leaves: executing},
	access.Rule[gate]{In: executing, Tools: []string{"edit", toolloop.WriteToolName, toolloop.EditFileToolName, "apply_patch"}, Check: checkWrite, Changes: access.Always, Leaves: executing},
	access.Rule[gate]{In: executing, Tools: []string{toolloop.RunProgramToolName, toolloop.BackgroundToolName, toolloop.ProjectCheckToolName}, Changes: access.Always},
	access.Rule[gate]{In: access.Every, Tools: []string{design.Name}, Check: onlyExecuteChanges(writesDesign, workflow.ErrPreExecuteToolBlocked), Changes: writesDesign, Leaves: executing},
	access.Rule[gate]{In: access.Every, Tools: []string{glossarytool.Name}, Check: onlyExecuteChanges(glossarytool.Changes, "terms change in the Execute stage: preview works here, so plan the change and make it there"), Changes: glossarytool.Changes, Leaves: executing},
	access.Rule[gate]{In: access.Every, Tools: []string{toolloop.RunScriptToolName}, Check: onlyExecuteChanges(runScriptWrites, toolloop.RunScriptToolName+" with write=true is only allowed in the Execute stage; run read-only here or move writes to Execute"), Changes: runScriptWrites, Leaves: executing},
	access.Rule[gate]{In: access.Every, Tools: append(append([]string{
		memorytool.HandoffName, memorytool.ReadName, memorytool.DiffName, memorytool.CommitName, memorytool.StateName, memorytool.RecallName, browser.Name,
	}, codeTools...), append(EveryStage, ToolWorkflowCheck, ToolWorkflowEvidence, ToolWorkflowDelta, ToolWorkflowHandoff, ToolWorkflowControl)...)},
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
		prompt, _ := input["prompt"].(string)
		return g.e.reserveScoutCall(g.marker.ID, prompt), input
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
	targets := toolloop.InputEditPaths(call.Input)
	text, ok := call.Input["path"].(string)
	if !ok {
		text, ok = call.Input["file_path"].(string)
	}
	if ok {
		targets = append(targets, text)
	}
	runDir := fspath.ResolveLenient(g.e.store.RunDir(g.marker.ID))
	outsideRun := func(path string) bool {
		target := workflow.ResolveInput(g.e.host.Cwd(), strings.TrimPrefix(path, "@"))
		if target == "" {
			return true
		}
		resolved := fspath.ResolveLenient(target)
		return !fspath.Within(runDir, resolved) || fspath.Same(runDir, resolved)
	}
	if len(targets) == 0 || slices.ContainsFunc(targets, outsideRun) {
		return workflow.ErrExecuteDirectWrite, nil
	}
	return "", nil
}

func (e *Engine) Close() error {
	e.scope.Close()
	return errors.Join(e.store.Close(), e.browser.Close(), e.semantic.Close())
}
