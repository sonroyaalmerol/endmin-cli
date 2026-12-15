package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/backend"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/checks"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/knowledge"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

type Config struct {
	AgentDir  string
	Models    modelconfig.Config
	Secrets   llm.SecretSource
	Skills    worker.SkillSource
	Events    func(kind string, data any)
	Scope     ScopeJudge
	ScopeTurn ScopeTurn
	Knowledge Indexer
	Env       []string
	Registry  *backend.Registry
}

type ScopeJudge interface {
	Judge(ctx context.Context, task string, o pipeline.Output) (pipeline.Verdict, string, error)
}

type ScopeTurn interface {
	Turn(ctx context.Context, stage, contract, summary string) (bool, string, error)
}

type Update = worker.Update

type InputAction string

const (
	InputContinue  InputAction = "continue"
	InputHandled   InputAction = "handled"
	InputTransform InputAction = "transform"
)

type InputEvent struct {
	Text      string
	Source    string
	HasImages bool
}

type InputResult struct {
	Action    InputAction     `json:"action,omitempty"`
	Text      string          `json:"text,omitempty"`
	SendAfter *ports.SendSpec `json:"sendAfter,omitempty"`
}

type ToolCallEvent struct {
	ID       string
	ToolName string
	Input    map[string]any
}

type UsageEvent struct {
	PromptTokens     int64
	CompletionTokens int64
	ContextWindow    int64
}

type AssistantMessage struct {
	StopReason   string
	ErrorMessage string
}

type AgentEndEvent struct {
	LastAssistant AssistantMessage
}

type SettledEvent struct {
	Aborted bool
}

type ToolResult struct {
	Text      string         `json:"text"`
	Details   map[string]any `json:"details,omitempty"`
	IsError   bool           `json:"isError,omitempty"`
	Terminate bool           `json:"terminate,omitempty"`
}

type queuedTask struct {
	Task      string
	SessionID string
	Prior     *workflow.PriorRef
	Stage     int
	Context   *string
}

type Engine struct {
	host     ports.Host
	runner   worker.Runner
	cfg      Config
	agentDir string
	store    workflow.Store
	discover *worker.DiscoverWorker
	impl     *worker.ImplementWorker
	ledger   *failover.Ledger

	mu             sync.Mutex
	fastWindowMu   sync.Mutex
	scopeMu        sync.Mutex
	queued         *queuedTask
	handoffReady   string
	handoffRejects map[string]int
	baseTools      []string
	adhoc          map[string]struct{}
	baselines      map[string]checks.Report
	scopeTurns     map[string]*scopeTurnState
}

func New(host ports.Host, runner worker.Runner, doer llm.Doer, cfg Config) *Engine {
	agentDir := cfg.AgentDir
	if agentDir == "" && host != nil {
		agentDir = host.AgentDir()
	}
	if runner == nil {
		runner = worker.ExecRunner{}
	}
	if doer == nil {
		doer = llm.DefaultDoer()
	}
	deps := worker.Deps{
		Host:     host,
		Runner:   runner,
		Doer:     doer,
		Store:    workflow.New(agentDir),
		Config:   worker.Config{Models: cfg.Models, Secrets: cfg.Secrets, Skills: cfg.Skills, Env: cfg.Env, Registry: cfg.Registry},
		Agy:      worker.NewAgyCatalog(runner),
		Loop:     worker.NewReviewLoop(),
		Registry: cfg.Registry,
	}
	if cfg.Knowledge == nil {
		cfg.Knowledge = knowledge.NewIndexer(deps.Store.DB())
	}
	return &Engine{
		host:           host,
		runner:         runner,
		cfg:            cfg,
		agentDir:       agentDir,
		store:          deps.Store,
		discover:       worker.NewDiscoverWorker(deps),
		impl:           worker.NewImplementWorker(deps),
		ledger:         failover.NewLedger(nil),
		handoffRejects: map[string]int{},
		baselines:      map[string]checks.Report{},
	}
}

func Describe(models modelconfig.Config) Description {
	return Description{Tools: toolSpecs(models), Commands: commandSpecs()}
}

func (e *Engine) Describe() Description {
	desc := Describe(e.cfg.Models)
	marker, live := e.liveMarker()
	if !live {
		return desc
	}
	schema, ok := pipeline.Lookup(stageID(marker.Stage))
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

func (e *Engine) Execute(ctx context.Context, tool, callID string, params json.RawMessage, onUpdate Update) (ToolResult, error) {
	switch tool {
	case ToolWorkflowStart:
		return e.workflowStart(ctx, params)
	case ToolWorkflowControl:
		return e.workflowControl(ctx, params)
	case ToolWorkflowHandoff:
		return e.workflowHandoff(ctx, params)
	case ToolWorkflowRead:
		return e.workflowRead(params)
	case ToolWorkflowLs:
		return e.workflowLs(params)
	case ToolWorkflowGrep:
		return e.workflowGrep(ctx, params)
	case ToolWorkflowKnowledgeSearch:
		return e.workflowKnowledgeSearch(ctx, params)
	case ToolWorkflowCheck:
		return e.workflowCheck(ctx, params)
	case ToolWorkflowEvidence:
		return e.workflowEvidence(ctx, params)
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
	case worker.ToolDiscoverWorkerName:
		var p worker.DiscoverParams
		if err := json.Unmarshal(params, &p); err != nil {
			return ToolResult{}, err
		}
		if reviewWorkerCall(p) {
			p.Evidence = e.reviewEvidenceFor(ctx, p.RunID)
		}
		res, err := e.discover.Execute(ctx, p, onUpdate)
		if err != nil || res.IsError {
			e.recordScoutFailure(p.RunID)
		}
		if err == nil && !res.IsError && p.Stage == string(role.Scout.Spec().Stage) && p.RunID != "" {
			e.indexKnowledge(ctx, p.RunID)
		}
		return adapt(res, err)
	case worker.ToolImplementWorkerName:
		var p worker.ImplementParams
		if err := json.Unmarshal(params, &p); err != nil {
			return ToolResult{}, err
		}
		if p.RunID == "" {
			if marker, live := e.liveMarker(); live {
				p.RunID = marker.ID
			}
		}
		res, err := e.impl.Execute(ctx, p, onUpdate)
		if calls, ok := e.recordImplementResult(p.RunID, err != nil || res.IsError); ok && err == nil {
			res.Text += fmt.Sprintf(workflow.ImplementBudgetFmt, calls, workflow.MaxImplementCalls)
		}
		return adapt(res, err)
	case worker.ToolRefineWorkerName:
		var p worker.RefineParams
		if err := json.Unmarshal(params, &p); err != nil {
			return ToolResult{}, err
		}
		if p.RunID == "" {
			if marker, live := e.liveMarker(); live {
				p.RunID = marker.ID
			}
		}
		res, err := e.impl.Refine(ctx, p, onUpdate)
		e.recordImplementResult(p.RunID, err != nil || res.IsError)
		return adapt(res, err)
	}
	return ToolResult{}, fmt.Errorf(ErrUnknownToolFmt, tool)
}

func (e *Engine) RunCommand(ctx context.Context, name, args string) error {
	switch name {
	case CmdWorkflow:
		return e.cmdWorkflow(ctx, args)
	case CmdWorkflowBegin:
		return e.cmdWorkflowBegin(ctx, args)
	case CmdWorkflowNext:
		return e.cmdWorkflowNext(ctx, args)
	case CmdWorkflowPause:
		return e.cmdWorkflowPause()
	case CmdWorkflowContinue:
		return e.cmdWorkflowContinue(ctx)
	case CmdWorkflowOverride:
		return e.cmdWorkflowOverride(args)
	case CmdWorkflowWorkers:
		return e.discover.BrowseLogs(ctx)
	}
	return fmt.Errorf(ErrUnknownCommandFmt, name)
}

func reviewWorkerCall(p worker.DiscoverParams) bool {
	if p.Stage == string(role.Reviewer.Spec().Stage) || len(p.ReviewPaths) > 0 {
		return true
	}
	return p.Stage == "" && modelconfig.IsAntigravity(p.Model)
}

func adapt(res worker.ToolResult, err error) (ToolResult, error) {
	if err != nil {
		return ToolResult{}, err
	}
	return ToolResult{Text: res.Text, Details: res.Details, IsError: res.IsError}, nil
}

func (e *Engine) inGit(ctx context.Context, cwd string) bool {
	result, err := e.runner.Run(ctx, "git", []string{"rev-parse", "--verify", "HEAD"}, worker.RunOpts{Cwd: cwd, Timeout: gitProbeTimeout, MaxBuffer: gitProbeBuffer}, nil)
	return err == nil && result.Code == 0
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

func (e *Engine) setHandoffReady(sessionID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.handoffReady = sessionID
}
