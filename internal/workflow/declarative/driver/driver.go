package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	corespec "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	declspec "github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/spec"
)

const (
	endStepName   = "end"
	errPrefix     = "declarative: "
	probeInterval = 250 * time.Millisecond
	approveAnswer = "Approve"
	rejectAnswer  = "Reject"
)

var (
	errWorkflowStopped = errors.New("declarative workflow stopped")
	errStepLimit       = errors.New("declarative workflow step limit exceeded")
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

type DeclarativeDriver struct {
	m    *declspec.Manifest
	deps adapter.Deps
	opts options

	mu         sync.Mutex
	state      Checkpoint
	briefText  string
	resultNote string
	runDir     string
	stepsRun   int
	finished   bool
	topIndex   map[string]int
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
		state:    Checkpoint{Attempts: map[string]int{}, Vars: map[string]string{}, Artifacts: map[string]string{}},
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
	d.mu.Lock()
	d.briefText = brief.Text()
	d.resultNote = ""
	d.state.StepIndex = idx
	d.state.StepName = d.m.Do[idx].Name
	d.state.Outcome = ""
	d.state.Report = ""
	d.state.Attempts = map[string]int{}
	d.state.Vars = map[string]string{}
	d.state.Artifacts = map[string]string{}
	d.mu.Unlock()
	return d.run(ctx, idx)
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
	_, err := d.runTop(ctx, start)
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
		d.deps.Finish(adapter.Finished{Workflow: d.m.Document.Name, Outcome: outcome, Report: report})
	}
}

func (d *DeclarativeDriver) runTop(ctx context.Context, start int) (bool, error) {
	steps := d.m.Do
	idx := start
	for idx < len(steps) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		step := &steps[idx]
		d.setPosition(idx, step.Name)
		target, end, err := d.executeStep(ctx, step)
		if err != nil {
			return false, err
		}
		if end {
			d.setPosition(len(steps), "")
			return true, nil
		}
		if target == "" {
			idx++
			if idx < len(steps) {
				d.setPosition(idx, steps[idx].Name)
			} else {
				d.setPosition(len(steps), "")
			}
			continue
		}
		if target == endStepName {
			d.setPosition(len(steps), "")
			return true, nil
		}
		next, ok := d.topIndex[target]
		if !ok {
			return false, fmt.Errorf(errPrefix+"step %q: then target %q is not a step", step.Name, target)
		}
		idx = next
		d.setPosition(idx, steps[idx].Name)
	}
	d.setPosition(len(steps), "")
	return false, nil
}

func (d *DeclarativeDriver) runSteps(ctx context.Context, steps []declspec.Step) (bool, error) {
	byName := make(map[string]int, len(steps))
	for i := range steps {
		byName[steps[i].Name] = i
	}
	idx := 0
	for idx < len(steps) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		step := &steps[idx]
		target, end, err := d.executeStep(ctx, step)
		if err != nil {
			return false, err
		}
		if end {
			return true, nil
		}
		if target == "" {
			idx++
			continue
		}
		if target == endStepName {
			return true, nil
		}
		next, ok := byName[target]
		if !ok {
			return false, fmt.Errorf(errPrefix+"step %q: then target %q is not a step", step.Name, target)
		}
		idx = next
	}
	return false, nil
}

func (d *DeclarativeDriver) executeStep(ctx context.Context, step *declspec.Step) (string, bool, error) {
	if err := d.countStep(); err != nil {
		return "", false, err
	}
	timeout := d.stepTimeout(step)
	stepCtx := ctx
	cancel := func() {}
	if timeout > 0 {
		stepCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	switch {
	case step.Call != nil:
		if step.Call.With.Approval {
			approved, err := d.askApproval(stepCtx, step)
			if err != nil {
				return "", false, err
			}
			if !approved {
				return "", false, fmt.Errorf("%w: step %q was rejected", errWorkflowStopped, step.Name)
			}
		}
		out, err := d.runCall(stepCtx, step, timeout)
		if err != nil {
			if ctx.Err() != nil {
				return "", false, ctx.Err()
			}
			d.setOutcome(string(corespec.OutcomeBlocked))
			return "", false, err
		}
		if out.Outcome == string(corespec.OutcomeBlocked) {
			return "", false, fmt.Errorf(errPrefix+"step %q reported blocked", step.Name)
		}
		target, end := resolveThen(step.Then)
		return target, end, nil
	case len(step.Switch) > 0:
		return d.evaluateSwitch(step)
	case step.Try != nil:
		end, err := d.runTry(stepCtx, step)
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
		if err := d.runWait(stepCtx, step); err != nil {
			if ctx.Err() != nil {
				return "", false, ctx.Err()
			}
			d.setOutcome(string(corespec.OutcomeBlocked))
			return "", false, err
		}
		d.setOutcome(string(corespec.OutcomeDone))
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

func (d *DeclarativeDriver) runCall(ctx context.Context, step *declspec.Step, timeout time.Duration) (StepOutput, error) {
	text, err := d.buildPrompt(step)
	if err != nil {
		return StepOutput{}, err
	}
	var out StepOutput
	if d.opts.stepRunner != nil {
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
		out, err = d.runStage(ctx, step, text, timeout)
	}
	if err != nil {
		return StepOutput{}, err
	}
	outcome := normalizeOutcome(out.Outcome)
	report := out.Report
	if name := strings.TrimSpace(step.Call.With.OutputArtifact); name != "" {
		path, err := d.writeArtifact(name, report)
		if err != nil {
			return StepOutput{}, err
		}
		d.setArtifact(name, path)
		d.setVar(name, exportValue(report, outcome))
	}
	if name := strings.TrimSpace(step.Call.With.Export.As); name != "" {
		d.setVar(name, exportValue(report, outcome))
	}
	d.setLast(outcome, report)
	return StepOutput{Outcome: outcome, Report: report}, nil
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

func (d *DeclarativeDriver) runStage(ctx context.Context, step *declspec.Step, text string, timeout time.Duration) (StepOutput, error) {
	models := d.deps.ModelConfig()
	role, ok := corespec.ParseRole(step.Call.With.Role)
	if !ok || strings.TrimSpace(step.Call.With.Role) == "" {
		role = corespec.Orchestrator
	}
	var current *corespec.Current
	if d.deps.Host != nil {
		current = d.deps.Host.Current()
	}
	key := firstModel(models.ChainFor(role, current))
	if key == "" {
		return StepOutput{}, fmt.Errorf(errPrefix+"no model configured for role %q", role)
	}
	provider, id, ok := strings.Cut(key, "/")
	if !ok || provider == "" || id == "" {
		return StepOutput{}, fmt.Errorf(errPrefix+"model %q is not a provider/id key", key)
	}
	client := llm.NewClient(models, llm.KeyResolver{Providers: models.Providers, AgentDir: d.deps.AgentDir, Secrets: d.deps.Secrets}, d.deps.Doer, d.deps.ToModel)
	client.Metrics = d.deps.Metrics
	if source, ok := d.deps.Secrets.(llm.AccountSource); ok {
		client.Accounts = source
	}
	loop := &toolloop.Loop{
		Client:       client,
		Model:        corespec.ModelRef{Provider: provider, ID: id},
		Stage:        corespec.StageBrief,
		SystemPrompt: stagePrompt.Text(),
		Prompt:       text,
		Workspace:    d.workspace(),
		AgentDir:     d.deps.AgentDir,
		Builtins:     slices.Clone(step.Call.With.Tools),
		Env:          d.deps.Env,
		Watch:        d.deps.Watch,
		Deadline:     timeout,
		Metrics:      d.deps.Metrics,
	}
	var (
		output corespec.StageOutput
		err    error
	)
	if corespec.IsAntigravity(key) {
		if d.deps.AgentLoop == nil {
			return StepOutput{}, fmt.Errorf(errPrefix+"no agent loop for model %q", key)
		}
		output, err = d.deps.AgentLoop(ctx, key, loop)
	} else {
		output, err = loop.Run(ctx)
	}
	if err != nil {
		return StepOutput{}, err
	}
	return StepOutput{Outcome: string(output.Outcome), Report: output.Markdown}, nil
}

func firstModel(keys []string) string {
	for _, key := range keys {
		if corespec.IsPattern(key) {
			continue
		}
		if _, _, ok := strings.Cut(key, "/"); ok {
			return key
		}
	}
	return ""
}

func (d *DeclarativeDriver) runTry(ctx context.Context, step *declspec.Step) (bool, error) {
	maxRetries := d.maxRetries()
	for {
		end, err := d.runSteps(ctx, step.Try.Do)
		if err == nil {
			return end, nil
		}
		if errors.Is(err, errWorkflowStopped) || errors.Is(err, errStepLimit) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return false, err
		}
		attempts := d.incrementAttempt(step.Name)
		if attempts <= maxRetries {
			continue
		}
		d.setOutcome(string(corespec.OutcomeBlocked))
		catch := matchCatch(step.Try.Catch, string(corespec.OutcomeBlocked))
		if catch == nil {
			return false, err
		}
		return d.runSteps(ctx, catch.Do)
	}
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
	var (
		answer string
		ok     bool
	)
	switch {
	case d.opts.approver != nil:
		answer, ok = d.opts.approver(ctx, title)
	case d.deps.Host != nil:
		answer, ok = d.deps.Host.Select(ctx, title, []string{approveAnswer, rejectAnswer})
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	return strings.EqualFold(strings.TrimSpace(answer), approveAnswer), nil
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
			b.Add("\n- ", name, ": ", vars[name])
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
				b.Add("\n", string(data))
			}
		}
		parts = append(parts, b.String())
	}
	return strings.Join(parts, "\n\n"), nil
}

func (d *DeclarativeDriver) promptText(step *declspec.Step) (string, error) {
	raw := step.Call.With.Prompt
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !looksLikePromptPath(trimmed) {
		return raw, nil
	}
	data, err := os.ReadFile(trimmed)
	if err != nil {
		return "", fmt.Errorf(errPrefix+"step %q: prompt %q: %w", step.Name, trimmed, err)
	}
	return strings.TrimSpace(string(data)), nil
}

func looksLikePromptPath(value string) bool {
	if filepath.IsAbs(value) {
		return true
	}
	for _, prefix := range []string{"./", "../", ".\\", "..\\"} {
		if strings.HasPrefix(value, prefix) {
			return true
		}
	}
	if strings.ContainsAny(value, " \t\r\n") {
		return false
	}
	if strings.ContainsAny(value, `/\`) {
		return true
	}
	switch strings.ToLower(filepath.Ext(value)) {
	case ".md", ".txt":
		return true
	default:
		return false
	}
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
	if d.m.Limits.MaxSteps > 0 {
		return d.m.Limits.MaxSteps
	}
	return declspec.DefaultMaxSteps
}

func (d *DeclarativeDriver) maxRetries() int {
	if d.m.Limits.MaxRetries > 0 {
		return d.m.Limits.MaxRetries
	}
	return declspec.DefaultMaxRetries
}

func (d *DeclarativeDriver) countStep() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stepsRun++
	if d.stepsRun > d.maxSteps() {
		return fmt.Errorf("%w: max_steps %d", errStepLimit, d.maxSteps())
	}
	return nil
}

func (d *DeclarativeDriver) incrementAttempt(name string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state.Attempts == nil {
		d.state.Attempts = map[string]int{}
	}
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
	if d.state.Vars == nil {
		d.state.Vars = map[string]string{}
	}
	d.state.Vars[name] = value
	d.mu.Unlock()
}

func (d *DeclarativeDriver) setArtifact(name, path string) {
	d.mu.Lock()
	if d.state.Artifacts == nil {
		d.state.Artifacts = map[string]string{}
	}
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

func (d *DeclarativeDriver) Close() error { return nil }

var _ adapter.Driver = (*DeclarativeDriver)(nil)
