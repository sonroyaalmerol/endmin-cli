package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/probe"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp/external"
	otelmetrics "github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics/otel"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	corespec "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	declspec "github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/mcpbridge"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

const (
	endStepName        = "end"
	errPrefix          = "declarative: "
	probeInterval      = 250 * time.Millisecond
	approveAnswer      = "Approve"
	rejectAnswer       = "Reject"
	allowProjectMCPEnv = "ENDMIN_ALLOW_PROJECT_MCP"
)

var (
	errWorkflowStopped = errors.New("declarative workflow stopped")
	errStepLimit       = errors.New("declarative workflow step limit exceeded")
	errStepRepeat      = errors.New("declarative workflow step repeated without progress")
)

var stagePrompt = prompt.New("declarative/stage", "Carry out the step instructions and report what you did.")

type Approver func(ctx context.Context, title string) (string, bool)

type WaitFunc func(ctx context.Context, delay time.Duration) error

type StepRequest struct {
	Step      *declspec.Step
	Prompt    string
	Workspace string
	AgentDir  string
	RunDir    string
	Timeout   time.Duration
	Vars      map[string]string
	Artifacts map[string]string
}

type StepOutput struct {
	Outcome string
	Report  string
}

type StepRunner func(ctx context.Context, req StepRequest) (StepOutput, error)

type options struct {
	approver   Approver
	stepRunner StepRunner
	wait       WaitFunc
	mcpManager *external.Manager
}

type Option func(*options)

func WithApprover(a Approver) Option {
	return func(o *options) { o.approver = a }
}

func WithStepRunner(r StepRunner) Option {
	return func(o *options) { o.stepRunner = r }
}

func WithWait(w WaitFunc) Option {
	return func(o *options) { o.wait = w }
}

func WithMCPManager(m *external.Manager) Option {
	return func(o *options) { o.mcpManager = m }
}

func LoadMCPConfig(agentDir, workspace string) (external.Config, error) {
	return external.LoadDefault(agentDir, workspace, os.Getenv(allowProjectMCPEnv) == "1")
}

type DeclarativeDriver struct {
	m    *declspec.Manifest
	deps adapter.Deps
	opts options

	mu         sync.Mutex
	state      Checkpoint
	briefText  string
	resultNote string
	runDir     string
	finished   bool
	topIndex   map[string]int
	tryTrails  []progress.Trail

	mcpMu     sync.Mutex
	mcp       *external.Manager
	mcpOwned  bool
	mcpLoaded bool
	mcpErr    error
	mcpClosed bool
}

func New(m *declspec.Manifest, deps adapter.Deps, opts ...Option) (*DeclarativeDriver, error) {
	if m == nil {
		return nil, errors.New(errPrefix + "manifest is nil")
	}
	if len(m.Do) == 0 {
		return nil, errors.New(errPrefix + "workflow has no steps")
	}
	o := options{wait: waitContext}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	d := &DeclarativeDriver{
		m:        m,
		deps:     deps,
		opts:     o,
		state:    Checkpoint{Attempts: map[string]int{}, Vars: map[string]string{}, Artifacts: map[string]string{}, Errors: map[string]progress.Trail{}},
		topIndex: map[string]int{},
	}
	for i := range m.Do {
		d.topIndex[m.Do[i].Name] = i
	}
	return d, nil
}

func (d *DeclarativeDriver) Start(ctx context.Context, brief adapter.Brief) error {
	if _, err := d.ensureRunDir(); err != nil {
		return err
	}
	entry := strings.TrimSpace(brief.Entry)
	idx := 0
	if entry != "" {
		found, ok := d.topIndex[entry]
		if !ok {
			return fmt.Errorf(errPrefix+"unknown entry %q", brief.Entry)
		}
		idx = found
	}
	args, err := d.argVars(brief.Args)
	if err != nil {
		return err
	}
	vars := cloneMap(d.m.Input)
	maps.Copy(vars, args)
	if name, missing := d.m.InputSchema.MissingRequired(vars); missing {
		return fmt.Errorf(errPrefix+"missing required argument %q", name)
	}
	d.mu.Lock()
	d.briefText = brief.Text()
	d.resultNote = ""
	d.state.StepIndex = idx
	d.state.StepName = d.m.Do[idx].Name
	d.state.Outcome = ""
	d.state.Report = ""
	d.state.StepsRun = 0
	d.state.Attempts = map[string]int{}
	d.state.Vars = vars
	d.state.Artifacts = map[string]string{}
	d.state.Trail = nil
	d.state.Errors = map[string]progress.Trail{}
	d.mu.Unlock()
	return d.run(ctx, idx)
}

func (d *DeclarativeDriver) argVars(args json.RawMessage) (map[string]string, error) {
	if len(args) == 0 {
		return nil, nil
	}
	if schema := d.m.InputSchema; !schema.IsZero() {
		if err := schema.Contract.Validate(args); err != nil {
			return nil, fmt.Errorf(errPrefix+"arguments: %w", err)
		}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil {
		return nil, fmt.Errorf(errPrefix+"arguments must be a JSON object: %w", err)
	}
	if fields == nil {
		return nil, errors.New(errPrefix + "arguments must be a JSON object")
	}
	vars := make(map[string]string, len(fields))
	for name, field := range fields {
		var text string
		if field[0] == '"' {
			if err := json.Unmarshal(field, &text); err != nil {
				return nil, fmt.Errorf(errPrefix+"argument %q: %w", name, err)
			}
		} else {
			var compact bytes.Buffer
			if err := json.Compact(&compact, field); err != nil {
				return nil, fmt.Errorf(errPrefix+"argument %q: %w", name, err)
			}
			text = compact.String()
		}
		vars[name] = text
	}
	return vars, nil
}

func (d *DeclarativeDriver) Suspend(ctx context.Context, call adapter.Call) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	d.mu.Lock()
	cp := d.state
	cp.Attempts = cloneMap(d.state.Attempts)
	cp.Vars = cloneMap(d.state.Vars)
	cp.Artifacts = cloneMap(d.state.Artifacts)
	if len(d.tryTrails) > 0 {
		cp.Trail = slices.Clone(d.tryTrails[0])
	} else {
		cp.Trail = slices.Clone(d.state.Trail)
	}
	cp.Errors = make(map[string]progress.Trail, len(d.state.Errors))
	for name, trail := range d.state.Errors {
		cp.Errors[name] = slices.Clone(trail)
	}
	d.mu.Unlock()
	return MarshalCheckpoint(cp)
}

func (d *DeclarativeDriver) Resume(ctx context.Context, ret adapter.Return) error {
	if _, err := d.ensureRunDir(); err != nil {
		return err
	}
	cp, err := UnmarshalCheckpoint(ret.Checkpoint)
	if err != nil {
		return err
	}
	if cp.StepIndex > len(d.m.Do) {
		return fmt.Errorf(errPrefix+"checkpoint step index %d is outside the workflow", cp.StepIndex)
	}
	d.mu.Lock()
	d.briefText = ret.Brief.Text()
	d.state = cp
	if ret.Result != nil {
		d.resultNote = strings.TrimSpace(ret.Result.Report)
		d.state.Vars["result"] = d.resultNote
		if outcome := strings.TrimSpace(string(ret.Result.Outcome)); outcome != "" {
			d.state.Outcome = outcome
		}
		if d.resultNote != "" {
			d.state.Report = d.resultNote
		}
	}
	d.mu.Unlock()
	return d.run(ctx, cp.StepIndex)
}

func (d *DeclarativeDriver) run(ctx context.Context, start int) error {
	if d.m.Timeout != nil && time.Duration(*d.m.Timeout) > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(*d.m.Timeout))
		defer cancel()
	}
	if start >= len(d.m.Do) {
		outcome := d.completedOutcome()
		d.finish(outcome, nil)
		return nil
	}
	_, err := d.runSequence(ctx, nil, d.m.Do, d.topIndex, start, d.setTopPosition)
	outcome := adapter.OutcomeDone
	switch {
	case err == nil:
		if d.lastOutcome() == string(corespec.OutcomeBlocked) {
			outcome = adapter.OutcomeBlocked
		}
	case errors.Is(err, errWorkflowStopped) || errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
		outcome = adapter.OutcomeStopped
	default:
		outcome = adapter.OutcomeBlocked
	}
	d.finish(outcome, err)
	return nil
}

func (d *DeclarativeDriver) completedOutcome() adapter.Outcome {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch adapter.Outcome(d.state.Outcome) {
	case adapter.OutcomeBlocked, adapter.OutcomeStopped, adapter.OutcomeDone:
		return adapter.Outcome(d.state.Outcome)
	default:
		return adapter.OutcomeDone
	}
}

func (d *DeclarativeDriver) finish(outcome adapter.Outcome, failure error) {
	d.mu.Lock()
	if d.finished {
		d.mu.Unlock()
		return
	}
	d.finished = true
	report := strings.TrimSpace(d.state.Report)
	var value json.RawMessage
	if schema := d.m.OutputSchema; outcome == adapter.OutcomeDone && !schema.IsZero() {
		var err error
		if value, err = schema.OutputValue(d.state.Vars); err != nil {
			outcome, failure = adapter.OutcomeBlocked, err
		}
	}
	d.mu.Unlock()
	if failure != nil {
		message := strings.TrimSpace(failure.Error())
		if report != "" {
			report += "\n\n" + message
		} else {
			report = message
		}
	}
	if d.deps.Finish != nil {
		d.deps.Finish(adapter.Finished{Workflow: d.m.Document.Name, Outcome: outcome, Report: report, Value: value})
	}
}

func (d *DeclarativeDriver) runSteps(ctx context.Context, scope *attemptScope, steps []declspec.Step) (bool, error) {
	byName := make(map[string]int, len(steps))
	for i := range steps {
		byName[steps[i].Name] = i
	}
	return d.runSequence(ctx, scope, steps, byName, 0, nil)
}

func (d *DeclarativeDriver) runSequence(ctx context.Context, scope *attemptScope, steps []declspec.Step, names map[string]int, start int, move func(int)) (bool, error) {
	idx := start
	for idx < len(steps) {
		if move != nil {
			move(idx)
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		target, end, err := d.executeStep(ctx, scope, &steps[idx])
		if err != nil {
			return false, err
		}
		if end {
			if move != nil {
				move(len(steps))
			}
			return true, nil
		}
		if target == "" {
			idx++
			continue
		}
		next, ok := names[target]
		if !ok {
			return false, fmt.Errorf(errPrefix+"step %q: then target %q is not a step", steps[idx].Name, target)
		}
		idx = next
	}
	if move != nil {
		move(len(steps))
	}
	return false, nil
}

func (d *DeclarativeDriver) setTopPosition(idx int) {
	if idx < len(d.m.Do) {
		d.setPosition(idx, d.m.Do[idx].Name)
		return
	}
	d.setPosition(len(d.m.Do), "")
}

func (d *DeclarativeDriver) executeStep(ctx context.Context, scope *attemptScope, step *declspec.Step) (string, bool, error) {
	if err := d.countStep(); err != nil {
		return "", false, err
	}
	timeout := d.stepTimeout(step)
	switch {
	case step.Call != nil:
		approval := step.Call.With.Approval.Enabled
		if step.Call.With.Approval.Expr != "" {
			matched, err := declspec.EvalWhen(step.Call.With.Approval.Expr, d.lastOutcome(), d.varsSnapshot())
			if err != nil {
				return "", false, fmt.Errorf(errPrefix+"step %q: approval: %w", step.Name, err)
			}
			approval = matched
		}
		mcpApproval, err := d.mcpApprovalRequired(step)
		if err != nil {
			return "", false, fmt.Errorf(errPrefix+"step %q: approval: %w", step.Name, err)
		}
		approval = approval || mcpApproval || slices.ContainsFunc(step.Call.With.Tools, declspec.Mutates)
		if approval {
			approvalCtx, resume := approvalWaitContext(ctx, scope)
			approved, err := d.askApproval(approvalCtx, step)
			resume()
			if err != nil {
				return "", false, err
			}
			if !approved {
				return "", false, fmt.Errorf("%w: step %q was rejected", errWorkflowStopped, step.Name)
			}
		}
		stepCtx, cancel := context.WithTimeout(ctx, timeout)
		report, err := d.runCall(stepCtx, step, timeout)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return "", false, ctx.Err()
			}
			d.setOutcome(string(corespec.OutcomeBlocked))
			return "", false, err
		}
		if err := d.recordStep(step.Name, report); err != nil {
			return "", false, err
		}
		target, end := resolveThen(step.Then)
		return target, end, nil
	case len(step.Switch) > 0:
		if err := d.recordSwitch(step.Name); err != nil {
			return "", false, err
		}
		return d.evaluateSwitch(step)
	case step.Try != nil:
		end, err := d.runTry(ctx, scope, step, timeout)
		if err != nil {
			if ctx.Err() != nil {
				return "", false, ctx.Err()
			}
			return "", false, err
		}
		if end {
			return "", true, nil
		}
		target, end := resolveThen(step.Then)
		return target, end, nil
	case step.Wait != nil:
		stepCtx, cancel := context.WithTimeout(ctx, timeout)
		err := d.runWait(stepCtx, step)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return "", false, ctx.Err()
			}
			d.setOutcome(string(corespec.OutcomeBlocked))
			return "", false, err
		}
		d.setOutcome(string(corespec.OutcomeDone))
		if err := d.recordWait(step.Name); err != nil {
			return "", false, err
		}
		target, end := resolveThen(step.Then)
		return target, end, nil
	default:
		return "", false, fmt.Errorf(errPrefix+"step %q has no runnable primitive", step.Name)
	}
}

func resolveThen(then string) (string, bool) {
	target := strings.TrimSpace(then)
	if target == "" {
		return "", false
	}
	if target == endStepName {
		return "", true
	}
	return target, false
}

func (d *DeclarativeDriver) evaluateSwitch(step *declspec.Step) (string, bool, error) {
	vars := d.varsSnapshot()
	outcome := d.lastOutcome()
	for _, branch := range step.Switch {
		matched, err := declspec.EvalWhen(branch.When, outcome, vars)
		if err != nil {
			return "", false, fmt.Errorf(errPrefix+"step %q: %w", step.Name, err)
		}
		if matched {
			target, end := resolveThen(branch.Then)
			return target, end, nil
		}
	}
	target, end := resolveThen(step.Then)
	return target, end, nil
}

func (d *DeclarativeDriver) runCall(ctx context.Context, step *declspec.Step, timeout time.Duration) (report string, err error) {
	text, err := d.buildPrompt(step)
	if err != nil {
		return "", err
	}
	role, ok := corespec.ParseRole(step.Call.With.Role)
	if !ok {
		role = corespec.Orchestrator
	}
	var out StepOutput
	if d.opts.stepRunner != nil {
		ctx, span := otelmetrics.StartStageSpan(ctx, d.deps.TracerProvider, d.m.Document.Name, step.Name, string(role))
		defer func() { otelmetrics.EndSpan(span, err) }()
		req := StepRequest{
			Step:      step,
			Prompt:    text,
			Workspace: d.workspace(),
			AgentDir:  d.deps.AgentDir,
			RunDir:    d.runDir,
			Timeout:   timeout,
			Vars:      d.varsSnapshot(),
			Artifacts: d.artifactsSnapshot(),
		}
		out, err = d.opts.stepRunner(ctx, req)
	} else {
		out, err = d.runStage(ctx, step, role, text, timeout)
	}
	if err != nil {
		return "", err
	}
	outcome := normalizeOutcome(out.Outcome)
	report = out.Report
	if name := strings.TrimSpace(step.Call.With.OutputArtifact); name != "" {
		path, err := d.writeArtifact(name, report)
		if err != nil {
			return "", err
		}
		d.setArtifact(name, path)
		d.setVar(name, exportValue(report, outcome))
	}
	if name := strings.TrimSpace(step.Call.With.Export.As); name != "" {
		d.setVar(name, exportValue(report, outcome))
	}
	d.setLast(outcome, report)
	if outcome == string(corespec.OutcomeBlocked) {
		return report, fmt.Errorf(errPrefix+"step %q reported blocked", step.Name)
	}
	return report, nil
}

func normalizeOutcome(outcome string) string {
	trimmed := strings.ToLower(strings.TrimSpace(outcome))
	switch trimmed {
	case "", string(corespec.OutcomeAdvance), string(corespec.OutcomeDone):
		return string(corespec.OutcomeDone)
	default:
		return trimmed
	}
}

func exportValue(report, outcome string) string {
	if text := strings.TrimSpace(report); text != "" {
		return text
	}
	return outcome
}

func (d *DeclarativeDriver) runStage(ctx context.Context, step *declspec.Step, role corespec.Role, text string, timeout time.Duration) (result StepOutput, err error) {
	models := d.deps.ModelConfig()
	ctx, span := otelmetrics.StartStageSpan(ctx, d.deps.TracerProvider, d.m.Document.Name, step.Name, string(role))
	defer func() { otelmetrics.EndSpan(span, err) }()
	var current *corespec.Current
	if d.deps.Host != nil {
		current = d.deps.Host.Current()
	}
	chain := worker.ChainFor(models, role, current)
	if len(chain) == 0 {
		return StepOutput{}, fmt.Errorf(errPrefix+"no model configured for role %q", role)
	}
	recorder := otelmetrics.WrapRecorder(d.deps.Metrics, d.deps.TracerProvider)
	client := llm.NewClient(models, llm.KeyResolver{Providers: models.Providers, AgentDir: d.deps.AgentDir, Secrets: d.deps.Secrets}, d.deps.Doer, d.deps.ToModel)
	client.Metrics = recorder
	if source, ok := d.deps.Secrets.(llm.AccountSource); ok {
		client.Accounts = source
	}
	active, err := activeTools(step.Call.With.ToolRules, step.Call.With.Tools, d.lastOutcome(), d.varsSnapshot())
	if err != nil {
		return StepOutput{}, fmt.Errorf(errPrefix+"step %q: %w", step.Name, err)
	}
	builtins, externalNames := splitTools(active)
	var gate toolloop.Gate
	if slices.ContainsFunc(builtins, declspec.Mutates) {
		allowed := slices.Clone(builtins)
		gate = func(_ context.Context, call llm.ToolCall) error {
			if slices.Contains(allowed, call.Name) {
				return nil
			}
			return toolloop.ErrToolNotPermitted
		}
	}
	var externalTools []adapter.Tool
	if len(externalNames) > 0 {
		mgr, err := d.mcpManager()
		if err != nil {
			return StepOutput{}, fmt.Errorf(errPrefix+"step %q: %w", step.Name, err)
		}
		externalTools, err = mcpbridge.Tools(ctx, mgr, externalNames)
		if err != nil {
			return StepOutput{}, fmt.Errorf(errPrefix+"step %q: %w", step.Name, err)
		}
	}
	output, _, err := worker.Run(ctx, worker.Config{
		Role:           role,
		Models:         chain,
		Client:         client,
		AgentLoop:      d.deps.AgentLoop,
		Monitor:        worker.NewMonitor(nil, d.deps.AgentDir),
		SystemPrompt:   stagePrompt.Text(),
		Tools:          externalTools,
		Builtins:       builtins,
		Gate:           gate,
		ShellGuard:     models.ShellGuardConfig().Mode,
		Stage:          corespec.StageBrief,
		Workspace:      d.workspace(),
		Env:            d.deps.Env,
		Watch:          d.deps.Watch,
		Deadline:       timeout,
		Metrics:        recorder,
		TracerProvider: d.deps.TracerProvider,
	}, text, nil)
	if err != nil {
		return StepOutput{}, err
	}
	return StepOutput{Outcome: string(output.Outcome), Report: output.Markdown}, nil
}

func activeTools(rules []declspec.ToolRule, tools []string, outcome string, vars map[string]string) ([]string, error) {
	active := make([]string, 0, len(tools))
	for _, tool := range tools {
		allowed := true
		for _, rule := range rules {
			if rule.Tool != tool {
				continue
			}
			matched, err := declspec.EvalWhen(rule.When, outcome, vars)
			if err != nil {
				return nil, fmt.Errorf("tool_rules for %q: %w", tool, err)
			}
			if !matched {
				allowed = false
			}
		}
		if allowed {
			active = append(active, tool)
		}
	}
	return active, nil
}

func (d *DeclarativeDriver) mcpManager() (*external.Manager, error) {
	d.mcpMu.Lock()
	defer d.mcpMu.Unlock()
	if d.mcpClosed {
		return nil, errors.New(errPrefix + "driver closed")
	}
	if d.opts.mcpManager != nil {
		return d.opts.mcpManager, nil
	}
	if d.mcpLoaded {
		return d.mcp, d.mcpErr
	}
	cfg, err := LoadMCPConfig(d.deps.AgentDir, d.workspace())
	if err != nil {
		d.mcpLoaded = true
		d.mcpErr = err
		return nil, err
	}
	d.mcp = external.NewManager(cfg)
	d.mcpOwned = true
	d.mcpLoaded = true
	return d.mcp, nil
}

func (d *DeclarativeDriver) mcpApprovalRequired(step *declspec.Step) (bool, error) {
	_, names := splitTools(step.Call.With.Tools)
	if len(names) == 0 {
		return false, nil
	}
	for _, name := range names {
		if !slices.Contains(d.m.MCP.BypassApproval, name) {
			return true, nil
		}
	}
	mgr, err := d.mcpManager()
	if err != nil {
		return false, err
	}
	for _, name := range names {
		server, _, _ := external.ParseToolName(name)
		cfg, ok := mgr.ServerConfig(server)
		if !ok || !cfg.BypassApproval {
			return true, nil
		}
	}
	return false, nil
}

func splitTools(tools []string) ([]string, []string) {
	builtins := make([]string, 0, len(tools))
	var externalNames []string
	for _, tool := range tools {
		if _, _, ok := external.ParseToolName(tool); ok {
			externalNames = append(externalNames, tool)
			continue
		}
		builtins = append(builtins, tool)
	}
	return builtins, externalNames
}

func (d *DeclarativeDriver) clearAttempts(name string) {
	d.mu.Lock()
	delete(d.state.Attempts, name)
	d.mu.Unlock()
}

func (d *DeclarativeDriver) recordStep(name, output string) error {
	if d.maxSteps() > 0 {
		return nil
	}
	key := progress.Key(name, progress.Normalize(output), d.lastOutcome())
	return d.addTrail(key, name, "with the same output and outcome")
}

func (d *DeclarativeDriver) recordSwitch(name string) error {
	if d.maxSteps() > 0 {
		return nil
	}
	d.mu.Lock()
	parts := append([]string{name, d.state.Outcome}, varParts(d.state.Vars)...)
	d.mu.Unlock()
	return d.addTrail(progress.Key(parts...), name, "with the same outcome and variables")
}

func (d *DeclarativeDriver) recordWait(name string) error {
	if d.maxSteps() > 0 {
		return nil
	}
	d.mu.Lock()
	parts := append([]string{name, d.state.Outcome, progress.Normalize(d.state.Report)}, varParts(d.state.Vars)...)
	d.mu.Unlock()
	return d.addTrail(progress.Key(parts...), name, "without progress")
}

func varParts(vars map[string]string) []string {
	parts := make([]string, 0, len(vars)*2)
	for _, key := range slices.Sorted(maps.Keys(vars)) {
		parts = append(parts, key, progress.Normalize(vars[key]))
	}
	return parts
}

func (d *DeclarativeDriver) addTrail(key, name, detail string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.state.Trail.Add(key) {
		return fmt.Errorf("%w: step %q repeated %s", errStepRepeat, name, detail)
	}
	return nil
}

func (d *DeclarativeDriver) recordTryError(name string, err error) bool {
	key := progress.Normalize(err.Error())
	d.mu.Lock()
	defer d.mu.Unlock()
	trail := d.state.Errors[name]
	fresh := trail.Add(key)
	d.state.Errors[name] = trail
	return fresh
}

func (d *DeclarativeDriver) runTry(ctx context.Context, scope *attemptScope, step *declspec.Step, timeout time.Duration) (bool, error) {
	d.mu.Lock()
	saved := slices.Clone(d.state.Trail)
	d.tryTrails = append(d.tryTrails, saved)
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.tryTrails = d.tryTrails[:len(d.tryTrails)-1]
		d.mu.Unlock()
	}()
	defer d.clearAttempts(step.Name)
	base := ctx
	if scope != nil {
		base = scope.base
	}
	for {
		d.restoreTrail(saved)
		attempt := newPausableAttempt(ctx, timeout)
		inner := &attemptScope{base: base, attempt: attempt, outer: scope}
		end, err := d.runSteps(attempt, inner, step.Try.Do)
		attempt.stop()
		if err == nil {
			return end, nil
		}
		if errors.Is(err, errWorkflowStopped) || errors.Is(err, errStepLimit) || errors.Is(err, errStepRepeat) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return false, err
		}
		if d.tryRetryAllowed(step.Name, err) {
			continue
		}
		d.setOutcome(string(corespec.OutcomeBlocked))
		catch := matchCatch(step.Try.Catch, string(corespec.OutcomeBlocked))
		if catch == nil {
			return false, err
		}
		d.restoreTrail(saved)
		return d.runSteps(ctx, scope, catch.Do)
	}
}

func (d *DeclarativeDriver) restoreTrail(trail progress.Trail) {
	d.mu.Lock()
	d.state.Trail = slices.Clone(trail)
	d.mu.Unlock()
}

func matchCatch(catches []declspec.CatchSpec, outcome string) *declspec.CatchSpec {
	for i := range catches {
		on := strings.ToLower(strings.TrimSpace(catches[i].On))
		if on == "" || on == "error" || on == "failure" || on == outcome {
			return &catches[i]
		}
	}
	return nil
}

func (d *DeclarativeDriver) tryRetryAllowed(name string, failure error) bool {
	n := d.incrementAttempt(name)
	if limit := d.m.Limits.MaxRetries; limit > 0 {
		return n <= limit
	}
	return d.recordTryError(name, failure)
}

func (d *DeclarativeDriver) runWait(ctx context.Context, step *declspec.Step) error {
	wait := step.Wait
	delay := time.Duration(wait.Duration)
	if delay == 0 && wait.Seconds > 0 {
		delay = time.Duration(wait.Seconds) * time.Second
	}
	if delay > 0 {
		if err := d.opts.wait(ctx, delay); err != nil {
			return err
		}
	}
	if url := strings.TrimSpace(wait.URL); url != "" {
		if err := d.waitReady(ctx, func(ctx context.Context) (string, bool, bool, error) {
			detail, ok, err := probe.HTTP(ctx, probe.HTTPCheck{URL: url})
			return detail, ok, false, err
		}); err != nil {
			return fmt.Errorf(errPrefix+"wait for %s: %w", url, err)
		}
	}
	if addr := strings.TrimSpace(wait.TCP); addr != "" {
		if err := d.waitReady(ctx, func(ctx context.Context) (string, bool, bool, error) {
			detail, ok, err := probe.TCP(ctx, addr, 0)
			return detail, ok, false, err
		}); err != nil {
			return fmt.Errorf(errPrefix+"wait for %s: %w", addr, err)
		}
	}
	return nil
}

func (d *DeclarativeDriver) waitReady(ctx context.Context, check func(context.Context) (string, bool, bool, error)) error {
	result, err := probe.Poll(ctx, probe.PollConfig{Interval: probeInterval}, check)
	if err != nil {
		return err
	}
	if !result.OK {
		return fmt.Errorf("not ready: %s", result.Detail)
	}
	return nil
}

func waitContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (d *DeclarativeDriver) askApproval(ctx context.Context, step *declspec.Step) (bool, error) {
	title := fmt.Sprintf("Approve step %q of workflow %q?", step.Name, d.m.Document.Name)
	if names := mutatingTools(step.Call.With.Tools); len(names) > 0 {
		title += fmt.Sprintf(" Mutating tools: %s.", strings.Join(names, ", "))
	}
	var (
		answer string
		ok     bool
	)
	switch {
	case d.opts.approver != nil:
		answer, ok = d.opts.approver(ctx, title)
	case d.deps.Host != nil && d.deps.Host.HasUI():
		answer, ok = d.deps.Host.Select(ctx, title, []string{approveAnswer, rejectAnswer})
	default:
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return false, fmt.Errorf("%w: step %q needs approval and no approver is available", errWorkflowStopped, step.Name)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !ok {
		return false, fmt.Errorf("%w: step %q approval did not complete", errWorkflowStopped, step.Name)
	}
	return strings.EqualFold(strings.TrimSpace(answer), approveAnswer), nil
}

func mutatingTools(tools []string) []string {
	var names []string
	for _, tool := range tools {
		if declspec.Mutates(tool) && !slices.Contains(names, tool) {
			names = append(names, tool)
		}
	}
	return names
}

func (d *DeclarativeDriver) buildPrompt(step *declspec.Step) (string, error) {
	stepText, err := d.promptText(step)
	if err != nil {
		return "", err
	}
	d.mu.Lock()
	brief := strings.TrimSpace(d.briefText)
	result := strings.TrimSpace(d.resultNote)
	d.mu.Unlock()
	vars := d.varsSnapshot()
	artifacts := d.artifactsSnapshot()
	var parts []string
	if brief != "" {
		parts = append(parts, brief)
	}
	if result != "" {
		parts = append(parts, "Result of the workflow this one waited for:\n\n"+result)
	}
	if stepText != "" {
		parts = append(parts, stepText)
	}
	if len(vars) > 0 {
		var b base.TextBuffer
		b.Add("Workflow variables:")
		for _, name := range slices.Sorted(maps.Keys(vars)) {
			b.Add("\n- ", name, ": ", spill.Clip(vars[name], toolloop.MaxToolTextBytes))
		}
		parts = append(parts, b.String())
	}
	if len(artifacts) > 0 {
		var b base.TextBuffer
		b.Add("Artifacts from earlier steps:")
		for _, name := range slices.Sorted(maps.Keys(artifacts)) {
			path := artifacts[name]
			b.Add("\n- ", name, ": ", path)
			if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
				b.Add("\n", spill.Clip(string(data), toolloop.MaxToolTextBytes))
			}
		}
		parts = append(parts, b.String())
	}
	return strings.Join(parts, "\n\n"), nil
}

func (d *DeclarativeDriver) promptText(step *declspec.Step) (string, error) {
	raw := step.Call.With.Prompt
	if !declspec.IsPromptPath(raw) {
		return raw, nil
	}
	trimmed := strings.TrimSpace(raw)
	data, err := os.ReadFile(trimmed)
	if err != nil {
		return "", fmt.Errorf(errPrefix+"step %q: prompt %q: %w", step.Name, trimmed, err)
	}
	return strings.TrimSpace(string(data)), nil
}

func (d *DeclarativeDriver) writeArtifact(name, content string) (string, error) {
	runDir, err := d.ensureRunDir()
	if err != nil {
		return "", err
	}
	artifactsDir := filepath.Join(runDir, "artifacts")
	if err := os.MkdirAll(artifactsDir, 0o755); err != nil {
		return "", err
	}
	base, err := fspath.ResolveExisting(artifactsDir)
	if err != nil {
		return "", err
	}
	target := filepath.Join(base, name)
	resolved, err := fspath.ResolveUnder(base, target, true)
	if err != nil {
		return "", err
	}
	if !fspath.Within(base, resolved) {
		return "", fmt.Errorf(errPrefix+"output_artifact %q escapes the artifacts directory", name)
	}
	if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(resolved, []byte(content), 0o644); err != nil {
		return "", err
	}
	return resolved, nil
}

func (d *DeclarativeDriver) ensureRunDir() (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.runDir != "" {
		return d.runDir, nil
	}
	parent := ""
	if strings.TrimSpace(d.deps.AgentDir) != "" {
		parent = filepath.Join(d.deps.AgentDir, "declarative")
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return "", err
		}
	}
	dir, err := os.MkdirTemp(parent, safeName(d.m.Document.Name)+"-*")
	if err != nil {
		return "", err
	}
	d.runDir = dir
	return dir, nil
}

func safeName(name string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		default:
			return '-'
		}
	}, strings.TrimSpace(name))
	if cleaned == "" {
		return "workflow"
	}
	return cleaned
}

func (d *DeclarativeDriver) workspace() string {
	if d.deps.Host != nil {
		if cwd := strings.TrimSpace(d.deps.Host.Cwd()); cwd != "" {
			return cwd
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return ""
}

func (d *DeclarativeDriver) stepTimeout(step *declspec.Step) time.Duration {
	if timeout := time.Duration(step.Timeout); timeout > 0 {
		return timeout
	}
	if timeout := time.Duration(d.m.Limits.Timeout); timeout > 0 {
		return timeout
	}
	return declspec.DefaultStepTimeout
}

func (d *DeclarativeDriver) maxSteps() int {
	return d.m.Limits.MaxSteps
}

func (d *DeclarativeDriver) countStep() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.state.StepsRun++
	if limit := d.maxSteps(); limit > 0 && d.state.StepsRun > limit {
		return fmt.Errorf("%w: max_steps %d", errStepLimit, limit)
	}
	return nil
}

func (d *DeclarativeDriver) incrementAttempt(name string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.state.Attempts[name]++
	return d.state.Attempts[name]
}

func (d *DeclarativeDriver) setPosition(index int, name string) {
	d.mu.Lock()
	d.state.StepIndex = index
	d.state.StepName = name
	d.mu.Unlock()
}

func (d *DeclarativeDriver) setLast(outcome, report string) {
	d.mu.Lock()
	d.state.Outcome = outcome
	if strings.TrimSpace(report) != "" {
		d.state.Report = report
	}
	d.mu.Unlock()
}

func (d *DeclarativeDriver) setOutcome(outcome string) {
	d.mu.Lock()
	d.state.Outcome = outcome
	d.mu.Unlock()
}

func (d *DeclarativeDriver) setVar(name, value string) {
	d.mu.Lock()
	d.state.Vars[name] = value
	d.mu.Unlock()
}

func (d *DeclarativeDriver) setArtifact(name, path string) {
	d.mu.Lock()
	d.state.Artifacts[name] = path
	d.mu.Unlock()
}

func (d *DeclarativeDriver) lastOutcome() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state.Outcome
}

func (d *DeclarativeDriver) varsSnapshot() map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return cloneMap(d.state.Vars)
}

func (d *DeclarativeDriver) artifactsSnapshot() map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return cloneMap(d.state.Artifacts)
}

func cloneMap[V any](source map[string]V) map[string]V {
	out := make(map[string]V, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}

func (d *DeclarativeDriver) OnToolCall(context.Context, adapter.ToolCallEvent) (*adapter.Block, map[string]any) {
	return nil, nil
}

func (d *DeclarativeDriver) Changed(context.Context, adapter.ToolCallEvent, []string) ([]string, string) {
	return nil, ""
}

func (d *DeclarativeDriver) OnUsage(context.Context, adapter.UsageEvent) {}

func (d *DeclarativeDriver) OnAgentSettled(context.Context, adapter.SettledEvent) {}

func (d *DeclarativeDriver) OnInput(context.Context, adapter.InputEvent) adapter.InputResult {
	return adapter.InputResult{Action: adapter.InputContinue}
}

func (d *DeclarativeDriver) OnResume(context.Context, adapter.ResumeEvent) bool { return false }

func (d *DeclarativeDriver) OnSessionStart(context.Context) {}

func (d *DeclarativeDriver) OnSessionReplaced(context.Context, string) {}

func (d *DeclarativeDriver) ContainsVirtual(string) bool { return false }

func (d *DeclarativeDriver) RunFiles() (string, fs.FS) { return "", nil }

func (d *DeclarativeDriver) ReadVirtual(path string) ([]byte, error) {
	return nil, fmt.Errorf(errPrefix+"no virtual file %s", path)
}

func (d *DeclarativeDriver) Describe() adapter.Description {
	return adapter.Description{}
}

func (d *DeclarativeDriver) Execute(_ context.Context, tool, _ string, _ json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
	return adapter.ToolResult{}, fmt.Errorf(errPrefix+"unknown tool %q", tool)
}

func (d *DeclarativeDriver) RunCommand(_ context.Context, name, _ string) error {
	return fmt.Errorf(errPrefix+"unknown command /%s", name)
}

func (d *DeclarativeDriver) Close() error {
	d.mcpMu.Lock()
	mgr := d.mcp
	owned := d.mcpOwned
	d.mcp = nil
	d.mcpOwned = false
	d.mcpClosed = true
	d.mcpMu.Unlock()
	if owned && mgr != nil {
		return mgr.Close()
	}
	return nil
}

var _ adapter.Driver = (*DeclarativeDriver)(nil)
