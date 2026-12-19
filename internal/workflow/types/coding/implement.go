package coding

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/codecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/principles"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/frontend"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/browser"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

const (
	SummaryLimit         = 6144
	implementerTimeout   = 40 * time.Minute
	refineTimeout        = 12 * time.Minute
	implementerMaxBuffer = 64 * 1024 * 1024
	errorTailRunes       = 1500
)

var (
	implementerQuotaRe         = regexp.MustCompile(`(?i)\b(?:402|429|quota|rate[- ]limit|insufficient balance|resource[_ -]exhausted)\b`)
	implementerOverloadRe      = regexp.MustCompile(`(?i)\b(?:500|502|503|504|529)\b|\boverloaded\b|\boverload\b|\bserver[_ ]overloaded\b|\btemporarily unavailable\b|\bservice unavailable\b|\btry again later\b|\bcapacity\b`)
	implementerOverloadBackoff = []time.Duration{2 * time.Second, 5 * time.Second}
	errImplementerStop         = errors.New("implementer: stop")
)

type ImplementParams struct {
	Prompt string `json:"prompt"`
	RunID  string `json:"runId,omitempty"`
	// deadline overrides how long the pass may run.
	deadline time.Duration
}

// RefineParams configure the refinement pass that reviews the complete change.
type RefineParams struct {
	Focus string `json:"focus,omitempty"`
	RunID string `json:"runId,omitempty"`
}

type ImplementResult struct {
	OK     bool
	Killed bool
	Edits  int
	Text   string
	Error  string
}

type ImplementInput struct {
	Key      string
	Prompt   string
	Deadline time.Duration
	RunID    string
	Cwd      string
	// Feed is where the pass shows what it does.
	Feed  *worker.Feed
	Mount *toolloop.Mount
	// Memory is the read-only persistent memory a delegated pass may consult. A
	// nil store gives the pass no memory tool and no memory slice.
	Memory *memory.Store

	// rules knows the project as it was before the pass.
	rules *codecheck.Tracker
}

func RunImplementer(ctx context.Context, runner adapter.Runner, cfg WorkerConfig, client *llm.Client, in ImplementInput) (ImplementResult, error) {
	reg := cfg.Registry
	if reg == nil {
		reg = agent.NewBackendRegistry(agent.BackendDeps{
			Config:  cfg.ModelConfig(),
			Secrets: cfg.Secrets,
		})
	}
	b, ref, err := reg.Resolve(in.Key)
	if err != nil {
		if reg.Policy().DisableAntigravity && spec.IsAntigravity(in.Key) {
			return ImplementResult{}, spec.ErrAntigravityDisabled
		}
		return ImplementResult{}, err
	}
	switch b.Kind() {
	case agent.KindACP:
		if cfg.Watch != nil {
			defer cfg.Watch(ctx, "", nil)()
		}
		return runACPImplementer(ctx, b, ref, cfg.ToModel, in)
	default:
		return runLoopImplementer(ctx, cfg, client, ref, in)
	}
}

// runACPImplementer drives one unattended ACP worker turn through the backend,
// so acp models reach implementer parity with agy and api ones.
func runACPImplementer(ctx context.Context, b agent.Backend, ref spec.ModelRef, gate *modelio.Gate, in ImplementInput) (ImplementResult, error) {
	res, err := b.ExecuteWorker(ctx, agent.WorkerRequest{
		Model:    ref.ID,
		Prompt:   in.Prompt + worker.AgentGuidance(in.Feed, in.Prompt),
		RunID:    in.RunID,
		Cwd:      in.Cwd,
		ReadOnly: false,
		Gate:     gate,
	})
	if err != nil {
		return ImplementResult{}, err
	}
	out := ImplementResult{Killed: res.Killed, Text: strings.TrimSpace(res.Text)}
	if in.Feed != nil && out.Text != "" {
		in.Feed.Add(base.Clip(out.Text, errorTailRunes))
	}
	if res.Code == 0 && !res.Killed {
		out.OK = true
		return out, nil
	}
	out.Error = strings.TrimSpace(res.Stderr)
	if out.Error == "" {
		if res.Killed {
			out.Error = ErrImplementerTimedOut
		} else {
			out.Error = ErrImplementerUnfinished
		}
	}
	out.Error = tailRunes(out.Error, errorTailRunes)
	return out, nil
}

func modelRef(key string) (spec.ModelRef, error) {
	provider, id, ok := strings.Cut(key, "/")
	if !ok || provider == "" || id == "" {
		return spec.ModelRef{}, fmt.Errorf("%w: %q", llm.ErrInvalidRequest, key)
	}
	return spec.ModelRef{Provider: provider, ID: id}, nil
}

func runImplementerWithRetries(ctx context.Context, runner adapter.Runner, cfg WorkerConfig, client *llm.Client, in ImplementInput) (ImplementResult, error) {
	result, err := RunImplementer(ctx, runner, cfg, client, in)
	for retry := range 2 {
		if err != nil || result.OK || result.Killed || result.Edits != 0 || ctx.Err() != nil || implementerQuotaRe.MatchString(result.Error) || !implementerOverloadRe.MatchString(result.Error) {
			break
		}
		var delay time.Duration
		if retry < len(implementerOverloadBackoff) {
			delay = implementerOverloadBackoff[retry]
		}
		if in.Feed != nil {
			in.Feed.Add(fmt.Sprintf(ImplementerOverloadRetryFmt, in.Key, delay))
		}
		if !waitImplementerRetry(ctx, delay) {
			break
		}
		result, err = RunImplementer(ctx, runner, cfg, client, in)
	}
	return result, err
}

func waitImplementerRetry(ctx context.Context, delay time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	if delay <= 0 {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

type implementerFailure struct {
	model string
	err   string
}

func implementerFailureSummary(failures []implementerFailure) string {
	if len(failures) == 1 {
		return failures[0].err
	}
	parts := make([]string, 0, len(failures))
	for _, failure := range failures {
		parts = append(parts, fmt.Sprintf("%s: %s", failure.model, failure.err))
	}
	return strings.Join(parts, "; ")
}

func runLoopImplementer(ctx context.Context, cfg WorkerConfig, client *llm.Client, ref spec.ModelRef, in ImplementInput) (ImplementResult, error) {
	if client == nil {
		return ImplementResult{}, toolloop.ErrNoClient
	}
	edits := 0
	tools := implementerTools(in.Cwd, in.Memory, cfg.Env)
	studio := design.Deps{Root: in.Cwd, Watch: cfg.Watch}
	if cfg.Browser != nil {
		tools = append(tools, cfg.Browser.Tool())
		studio.Renderer = cfg.Browser
	}
	tools = append(tools, design.New(studio).Tool())
	own := &frontend.Look{}
	_, noModule := os.Stat(filepath.Join(in.Cwd, "go.mod"))
	checked := &goChecked{off: noModule != nil}
	loop := &toolloop.Loop{
		Client:        client,
		Model:         ref,
		Stage:         spec.StageImplement,
		Metrics:       cfg.Metrics,
		SystemPrompt:  ImplementerSystemPrompt.Text(),
		Prompt:        in.Prompt,
		Workspace:     in.Cwd,
		Mount:         in.Mount,
		Tools:         tools,
		Builtins:      ImplementerBuiltins,
		Gate:          toolloop.AllowAll,
		Watch:         cfg.Watch,
		Env:           cfg.Env,
		ShellGuard:    cfg.ModelConfig().ShellGuardConfig().Mode,
		ShellApproval: shellApproval(cfg.Ask),
		MaxTurns:      toolloop.DefaultMaxTurns,
		Deadline:      cmp.Or(in.Deadline, implementerTimeout),
		OnEvent: func(event toolloop.LoopEvent) {
			checked.observe(event)
			if event.Kind == toolloop.LoopToolStart && (event.Name == toolloop.WriteToolName || event.Name == toolloop.EditToolName || event.Name == toolloop.EditFileToolName) {
				edits++
				own.Edited(event.Text)
				if cfg.Look != nil {
					cfg.Look.Edited(event.Text)
				}
			}
			if event.Kind == toolloop.LoopToolStart && event.Name == browser.Name {
				own.Browsed(event.Text)
			}
		},
	}
	keepsRules := reviewRules(ctx, in.rules)
	loop.Review = func(spec.StageOutput) error {
		if err := checked.problem(); err != nil {
			return err
		}
		if err := keepsRules(); err != nil || cfg.Browser == nil {
			return err
		}
		return own.Check()
	}
	output, err := worker.RunLoop(ctx, cfg.AgentLoop, in.Feed, loop)
	if err != nil {
		return ImplementResult{Edits: edits, Error: err.Error()}, err
	}
	return ImplementResult{OK: true, Edits: edits, Text: strings.TrimSpace(output.Markdown)}, nil
}

// goChecked holds back a pass that changed Go files after its last passing
// go_check, so a worker never reports code that does not build.
type goChecked struct {
	mu      sync.Mutex
	off     bool
	pending bool
	asked   bool
}

func (g *goChecked) observe(event toolloop.LoopEvent) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case event.Kind == toolloop.LoopToolStart && (event.Name == toolloop.WriteToolName || event.Name == toolloop.EditToolName || event.Name == toolloop.EditFileToolName):
		if strings.Contains(event.Text, `.go"`) {
			g.pending = true
		}
	case event.Kind == toolloop.LoopToolResult && event.Name == toolloop.GoCheckToolName && !event.Failed:
		first, _, _ := strings.Cut(event.Text, "\n")
		if strings.HasSuffix(strings.TrimSpace(first), ": pass") {
			g.pending = false
		}
	}
}

func (g *goChecked) problem() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.off || !g.pending || g.asked {
		return nil
	}
	g.asked = true
	return errors.New(goUncheckedText)
}

func shellApproval(ask guard.Asker) guard.Approval {
	if ask == nil {
		return nil
	}
	return guard.Ask(ask)
}

func tailRunes(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	return string(runes[len(runes)-n:])
}

type ImplementWorker struct {
	deps Deps
	skipLedger
}

// skipLedger holds a worker's failover ledger, which ClearSkipped resets so a
// new stage retries models an earlier stage skipped.
type skipLedger struct {
	mu     sync.Mutex
	ledger *failover.Ledger
}

func newSkipLedger() skipLedger { return skipLedger{ledger: failover.NewLedger(nil)} }

func (l *skipLedger) ClearSkipped() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ledger = failover.NewLedger(nil)
}

func (l *skipLedger) failoverLedger() *failover.Ledger {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ledger
}

func NewImplementWorker(deps Deps) *ImplementWorker {
	return &ImplementWorker{deps: deps.withDefaults(), skipLedger: newSkipLedger()}
}

func (w *ImplementWorker) walk(ctx context.Context, ledger *failover.Ledger, notes *[]string, try func(string) error) (string, error) {
	return failover.Walk(ctx, failover.WalkOptions{
		Slot:     string(spec.Implementer),
		List:     w.deps.Config.ModelConfig().ChainFor(spec.Implementer, w.deps.Host.Current()),
		Runnable: w.deps.runnable(ctx),
		Ledger:   ledger,
		Metrics:  w.deps.Config.Metrics,
		Try:      try,
		OnSkip: func(model, reason string) {
			*notes = append(*notes, fmt.Sprintf("%s: %s", model, reason))
		},
	})
}

func (w *ImplementWorker) Execute(ctx context.Context, params ImplementParams, onUpdate adapter.Update) (adapter.ToolResult, error) {
	return w.execute(ctx, params, ImplementNextHint, onUpdate)
}

// Refine runs one implementation pass whose instructions are the review of the
// complete body of work, so cleanup never needs an open-ended implement loop.
func (w *ImplementWorker) Refine(ctx context.Context, params RefineParams, onUpdate adapter.Update) (adapter.ToolResult, error) {
	prompt := RefineInstructions
	if focus := strings.TrimSpace(params.Focus); focus != "" {
		prompt += fmt.Sprintf(RefineFocusFmt, focus)
	}
	return w.execute(ctx, ImplementParams{Prompt: prompt, RunID: params.RunID, deadline: refineTimeout}, RefineNextHint, onUpdate)
}

func (w *ImplementWorker) execute(ctx context.Context, params ImplementParams, next string, onUpdate adapter.Update) (adapter.ToolResult, error) {
	host := w.deps.Host
	store := w.deps.Store
	if params.RunID == "" {
		return adapter.ToolResult{}, errors.New(ErrImplementerStage)
	}
	if w.deps.Loop != nil && w.deps.Loop.Exhausted(params.RunID) {
		return adapter.ToolResult{Text: ReviewLoopStopText, IsError: true}, nil
	}
	run := store.RunDir(params.RunID)
	cwdNote, err := store.ReadFile(filepath.Join(run, "cwd.txt"))
	if err != nil {
		return adapter.ToolResult{}, err
	}
	cwd := host.Cwd()
	if strings.TrimSpace(string(cwdNote)) != cwd {
		return adapter.ToolResult{}, errors.New(ErrRunDifferentDir2)
	}
	taskBytes, err := store.ReadFile(filepath.Join(run, "task.md"))
	if err != nil {
		return adapter.ToolResult{}, err
	}
	plan := NoPlanFile
	if planBytes, err := store.ReadFile(filepath.Join(run, "03_plan", "output", "plan.md")); err == nil {
		plan = string(planBytes)
	}
	prompt := ImplementerPrompt(string(taskBytes), plan, params.Prompt)
	if advice := frontend.Scan(cwd).Guidance(string(taskBytes) + "\n" + params.Prompt); advice != "" {
		prompt += "\n\n" + advice
	}
	if advice := design.Guidance(string(taskBytes) + "\n" + params.Prompt); advice != "" {
		prompt += "\n\n" + advice
	}
	brief := strings.TrimSpace(string(taskBytes)) + "\n\n" + strings.TrimSpace(params.Prompt)
	said := []string{string(taskBytes)}
	if overrides, err := store.ReadFile(filepath.Join(run, workflow.OverridesNote)); err == nil {
		said = append(said, string(overrides))
	}
	return w.pass(ctx, passInput{runID: params.RunID, run: run, cwd: cwd, prompt: prompt, brief: brief, said: said, next: next, deadline: params.deadline}, onUpdate)
}

// passInput is one implementation pass: of a run, or lent to another
// workflow, which has none.
type passInput struct {
	runID, run, cwd string
	prompt, brief   string
	said            []string
	next            string
	deadline        time.Duration
}

func (w *ImplementWorker) pass(ctx context.Context, in passInput, onUpdate adapter.Update) (adapter.ToolResult, error) {
	host, store, runner := w.deps.Host, w.deps.Store, w.deps.Runner
	params := struct {
		RunID    string
		deadline time.Duration
	}{in.runID, in.deadline}
	prompt, cwd, run, next := in.prompt, in.cwd, in.run, in.next
	// The implementer gets the read-only memory slice for the paths the step
	// names, so a durable rule reaches the pass that writes the code.
	if block := workerMemoryBlock(w.deps.Memory, handoffPaths(in.cwd, in.brief)); block != "" {
		prompt += "\n\n" + block
	}
	rulesID := params.RunID
	if rulesID == "" {
		rulesID = "lent-" + host.NewID()
	}
	var (
		model      string
		notes      []string
		failures   []implementerFailure
		feed       *worker.Feed
		result     ImplementResult
		lastRunErr error
	)
	pass := w.deps.rules.begin(ctx, rulesID, cwd, in.said...)
	try := func(candidate string) error {
		feed = w.deps.Monitor.Start(spec.Implementer, candidate, onUpdate, notes...)
		model = candidate
		result, lastRunErr = runImplementerWithRetries(ctx, runner, w.deps.Config, w.deps.client(), ImplementInput{Key: candidate, RunID: params.RunID, Prompt: prompt, Deadline: params.deadline, Cwd: cwd, Feed: feed, Mount: w.deps.mount(params.RunID), Memory: w.deps.Memory, rules: pass})
		feed.Finish(implementFeedSummary(result, lastRunErr))
		if lastRunErr != nil {
			failures = append(failures, implementerFailure{model: candidate, err: lastRunErr.Error()})
			return lastRunErr
		}
		if result.OK {
			return nil
		}
		failures = append(failures, implementerFailure{model: candidate, err: result.Error})
		if result.Killed || result.Edits != 0 {
			return errImplementerStop
		}
		kind := failover.ClassifyText(result.Error)
		if kind == failover.None && implementerQuotaRe.MatchString(result.Error) {
			kind = failover.RateLimit
			if failover.QuotaFailure(result.Error) {
				kind = failover.Quota
			}
		}
		if kind != failover.None {
			return failover.With(kind, errImplementerStop)
		}
		return errImplementerStop
	}
	ledger := w.failoverLedger()
	if params.RunID != "" {
		ctx = metrics.WithScope(ctx, metrics.CallScope{RunID: params.RunID})
	}
	walked, walkErr := w.walk(ctx, ledger, &notes, try)
	if walked != "" {
		model = walked
	}
	if walkErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			if lastRunErr != nil {
				return adapter.ToolResult{}, lastRunErr
			}
			return adapter.ToolResult{}, ctxErr
		}
		if lastRunErr != nil && errors.Is(lastRunErr, toolloop.ErrMaxTurns) {
			details := map[string]any{"model": model}
			if len(notes) > 0 {
				details["notes"] = notes
			}
			return adapter.ToolResult{Text: fmt.Sprintf(MaxTurnsAdviceFmt, toolloop.DefaultMaxTurns), Details: details, IsError: true}, nil
		}
		if lastRunErr != nil && errors.Is(walkErr, lastRunErr) {
			return adapter.ToolResult{}, lastRunErr
		}
	}
	entries, statusErr := git.Open(cwd).Status(ctx)
	changed := strings.TrimSpace(git.StatusText("", entries))
	switch {
	case statusErr != nil:
		// Saying there are no changes would be wrong: nobody knows.
		changed = "unknown, as git status failed: " + tailRunes(statusErr.Error(), errorTailRunes)
	case changed == "":
		changed = NoWorkingTreeChanges
	}
	if walkErr != nil {
		if len(failures) == 0 {
			details := map[string]any{DetailNoModel: true}
			if len(notes) > 0 {
				details["notes"] = notes
			}
			return adapter.ToolResult{
				Text:    fmt.Sprintf(NoImplementationModelFmt, strings.Join(notes, "; ")),
				Details: details,
				IsError: true,
			}, nil
		}
		next := ""
		if ledger.Dead(model) {
			next = ProviderSkippedNote
		}
		details := map[string]any{"model": model, "edits": result.Edits}
		if len(notes) > 0 {
			details["notes"] = notes
		}
		return adapter.ToolResult{
			Text:    fmt.Sprintf(ImplementerFailedFmt, model, implementerFailureSummary(failures), next, feed.Path(), changed),
			Details: details,
			IsError: true,
		}, nil
	}
	details := map[string]any{"model": model, "edits": result.Edits}
	if len(notes) > 0 {
		details["notes"] = notes
	}
	report := TruncateHead(result.Text, SummaryLimit).Content
	if run == "" {
		return adapter.ToolResult{
			Text:    fmt.Sprintf(LentDoneFmt, model, result.Edits, feed.Path(), report, changed, openRules(rulesOpenFmt, pass.Findings(ctx))),
			Details: details,
		}, nil
	}
	artifact, err := WriteWorkerArtifact(store, filepath.Join(run, "04_execute", "output"), string(spec.Implementer.Spec().Stage), fmt.Sprintf(ImplementArtifactFmt, model, report, changed))
	if err != nil {
		return adapter.ToolResult{}, err
	}
	host.AppendEntry(workflow.WorkerReceiptType, map[string]any{
		"runId":    params.RunID,
		"stage":    string(spec.Implementer.Spec().Stage),
		"artifact": artifact,
		"model":    model,
	})
	return adapter.ToolResult{
		Text:    fmt.Sprintf(ImplementationDoneFmt, model, result.Edits, artifact, feed.Path(), report, changed, openRules(rulesOpenFmt, pass.Findings(ctx))+next),
		Details: details,
	}, nil
}

const (
	implementerPromptRole            = "You are the implementation worker for an autonomous coding workflow. An orchestrator reviews your result."
	implementerPromptRules           = "Implement only the scope assigned in the Orchestrator instructions for this pass: edit files, then run the checks that scope names and fix failures you caused. The attached plan is context only: leave unassigned plan steps untouched. Follow the repository's conventions. Do not commit, push, or switch branches unless the task says so. Do not touch unrelated files or revert changes you did not make. Bash already runs in the workspace root, so never prefix a command with cd. Run go build, vet, test and gofmt with go_check (kind fmt lists unformatted files), which reports only failures and takes race: true for the race detector, never through bash with -v or piped into head or tail. Do not read a file again after edit_file: the diff it returns is the change. " + TestUsefulnessRule + " " + TestWritingRule
	implementerPromptTaskFmt         = "Task:\n%s"
	implementerPromptPlanFmt         = "Plan (context only; implement only the step or fix assigned in Orchestrator instructions below):\n%s"
	implementerPromptInstructionsFmt = "Orchestrator instructions (these take precedence for this pass):\n%s"
	implementerPromptDirect          = "Make the changes directly: do not write a plan document, ask for approval, or start subagents, background tasks, or timers."
	implementerPromptReport          = "Finish with a terse bullet report (at most 200 words): files changed, checks run with results, the break each new test was shown to fail against, deviations from the plan and why, and anything unfinished or uncertain. Do not claim checks you did not run."
)

func ImplementerPrompt(task, plan, instructions string) string {
	parts := []string{
		implementerPromptRole,
		implementerPromptRules,
		strings.TrimSpace(codecheck.Rules.Text().String()),
		strings.TrimSpace(principles.Rules(principles.ForWriters).String()),
		strings.TrimSpace(prosecheck.WriterRules().String()),
		fmt.Sprintf(implementerPromptTaskFmt, strings.TrimSpace(task)),
		fmt.Sprintf(implementerPromptPlanFmt, strings.TrimSpace(plan)),
		fmt.Sprintf(implementerPromptInstructionsFmt, strings.TrimSpace(instructions)),
		implementerPromptDirect,
		implementerPromptReport,
	}
	return strings.Join(parts, "\n\n")
}

func implementFeedSummary(result ImplementResult, runErr error) string {
	if runErr != nil {
		return worker.Outcome(runErr)
	}
	if result.Killed {
		return worker.Killed
	}
	if !result.OK {
		return worker.Failure(result.Error)
	}
	return worker.Done
}
