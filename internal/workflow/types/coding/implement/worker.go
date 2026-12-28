package implement

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/frontend"
	codegraphtools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"
	memorytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/rules"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

const (
	refineTimeout = 12 * time.Minute

	DetailModel         = "model"
	DetailArtifact      = "artifact"
	DetailNotes         = "notes"
	DetailUnsubmitted   = "unsubmitted"
	DetailRecentTools   = "recentTools"
	DetailPartialReport = "partialReport"
	partialReportBytes  = 4096
	workerReceiptRunID  = "runId"
	workerReceiptStage  = "stage"
	projectPathMaxLen   = 240
	projectPathLimit    = 16
)

var errImplementerStop = errors.New("implementer: stop")

type WorkerDeps struct {
	Host     spec.Host
	Runner   adapter.Runner
	Store    workflow.Store
	Config   Config
	Monitor  *worker.Monitor
	Memory   *memory.Store
	Rules    *rules.RuleBook
	Client   func() *llm.Client
	Runnable func(context.Context) failover.Runnable
	Mount    func(runID string) *toolloop.Mount
}

type Worker struct {
	deps WorkerDeps
	SkipLedger
	SemanticTools  func(cwd string, addDirs []string) []toolloop.Tool
	PriorFailures  func(runID string) []projectcheck.TestID
	RecordMutation func(ctx context.Context, runID string, mutation toolloop.MutationResult) error
	RecentEvidence func(ctx context.Context, runID string) string
}

type SkipLedger struct {
	mu     sync.Mutex
	ledger *failover.Ledger
}

func NewSkipLedger() SkipLedger { return SkipLedger{ledger: failover.NewLedger(nil)} }

func (l *SkipLedger) ClearSkipped() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ledger = failover.NewLedger(nil)
}

func (l *SkipLedger) UseLedger(ledger *failover.Ledger) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ledger = ledger
}

func (l *SkipLedger) Ledger() *failover.Ledger {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ledger
}

func NewWorker(deps WorkerDeps) *Worker {
	return &Worker{deps: deps, SkipLedger: NewSkipLedger()}
}

func (w *Worker) Rules() *rules.RuleBook { return w.deps.Rules }

func (w *Worker) Lend(ctx context.Context, cwd, prompt, brief string, onUpdate adapter.Update) (adapter.ToolResult, error) {
	return w.pass(ctx, passInput{cwd: cwd, prompt: prompt, brief: brief}, onUpdate)
}

func (w *Worker) Walk(ctx context.Context, ledger *failover.Ledger, notes *[]string, try func(string) error) (string, error) {
	return failover.Walk(ctx, failover.WalkOptions{
		Slot:     string(spec.Implementer),
		List:     w.deps.Config.ModelConfig().ChainFor(spec.Implementer, w.deps.Host.Current()),
		Runnable: w.deps.Runnable(ctx),
		Ledger:   ledger,
		Metrics:  w.deps.Config.Metrics,
		Try:      try,
		OnSkip: func(model, reason string) {
			*notes = append(*notes, fmt.Sprintf("%s: %s", model, reason))
		},
	})
}

func (w *Worker) Execute(ctx context.Context, params ImplementParams, onUpdate adapter.Update) (adapter.ToolResult, error) {
	return w.execute(ctx, params, ImplementNextHint, onUpdate)
}

func (w *Worker) Refine(ctx context.Context, params RefineParams, onUpdate adapter.Update) (adapter.ToolResult, error) {
	prompt := RefineInstructions
	if focus := strings.TrimSpace(params.Focus); focus != "" {
		prompt += fmt.Sprintf(RefineFocusFmt, focus)
	}
	return w.execute(ctx, ImplementParams{Prompt: prompt, RunID: params.RunID, Deadline: refineTimeout}, RefineNextHint, onUpdate)
}

func (w *Worker) execute(ctx context.Context, params ImplementParams, next string, onUpdate adapter.Update) (adapter.ToolResult, error) {
	host := w.deps.Host
	store := w.deps.Store
	if params.RunID == "" {
		return adapter.ToolResult{}, errors.New(ErrImplementerStage)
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
	taskBytes, err := store.ReadFile(filepath.Join(run, workflow.TaskNote))
	if err != nil {
		return adapter.ToolResult{}, err
	}
	plan := NoPlanFile
	if planBytes, err := store.ReadFile(store.ArtifactPath(params.RunID, workflow.StagePlan)); err == nil {
		plan = w.briefPlan(ctx, params.RunID, string(planBytes), params.PlanStep)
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
	return w.pass(ctx, passInput{runID: params.RunID, run: run, cwd: cwd, prompt: prompt, brief: brief, said: said, next: next, deadline: params.Deadline}, onUpdate)
}

type passInput struct {
	runID, run, cwd string
	prompt, brief   string
	said            []string
	next            string
	deadline        time.Duration
}

func (w *Worker) pass(ctx context.Context, in passInput, onUpdate adapter.Update) (out adapter.ToolResult, err error) {
	host, store, runner := w.deps.Host, w.deps.Store, w.deps.Runner
	var addDirs []string
	if host != nil {
		addDirs = host.AddDirs()
	}
	params := struct {
		RunID    string
		deadline time.Duration
	}{in.runID, in.deadline}
	prompt, cwd, run, next := in.prompt, in.cwd, in.run, in.next
	if block := MemoryBlock(w.deps.Memory, ProjectPaths(in.cwd, in.brief)); block != "" {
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
	defer func() {
		if feed != nil {
			if out.Details == nil {
				out.Details = map[string]any{}
			}
			out.Details[DetailRecentTools] = feed.RecentTools()
			if result.Killed {
				out.Details["killed"] = true
			}
		}
	}()
	pass := w.deps.Rules.Begin(ctx, rulesID, cwd, in.said...)
	checked := NewProjectChecked(ctx, cwd)
	if w.PriorFailures != nil {
		checked.AddFailedTests(w.PriorFailures(params.RunID))
	}
	var mutated func(toolloop.MutationResult)
	if w.RecordMutation != nil && params.RunID != "" {
		mutated = func(mutation toolloop.MutationResult) {
			if err := w.RecordMutation(ctx, params.RunID, mutation); err != nil {
				feed.Add("mutation evidence not saved: " + err.Error())
			}
		}
	}
	try := func(candidate string) error {
		feed = w.deps.Monitor.Start(spec.Implementer, candidate, onUpdate, notes...)
		model = candidate
		result, lastRunErr = RunImplementerWithRetries(ctx, runner, w.deps.Config, w.deps.Client(), ImplementInput{Key: candidate, RunID: params.RunID, Prompt: prompt, Deadline: params.deadline, Cwd: cwd, AddDirs: addDirs, Feed: feed, Mount: w.deps.Mount(params.RunID), Memory: w.deps.Memory, Tools: append(LoopTools(cwd, w.deps.Memory, w.deps.Config.Env), w.SemanticTools(cwd, addDirs)...), Rules: pass, Checked: checked, Review: rules.Review, Mutated: mutated})
		feed.Finish(implementFeedSummary(result, lastRunErr))
		if lastRunErr != nil {
			failures = append(failures, implementerFailure{model: candidate, err: lastRunErr.Error()})
			return lastRunErr
		}
		if result.OK {
			return nil
		}
		failures = append(failures, implementerFailure{model: candidate, err: result.Error})
		if result.Killed || result.Unverified || result.Edits != 0 {
			return errImplementerStop
		}
		kind := failover.ClassifyText(result.Error)
		if kind == failover.None && QuotaError(result.Error) {
			kind = failover.RateLimit
			if failover.QuotaFailure(result.Error) {
				kind = failover.Quota
			}
		}
		if kind != failover.None {
			return failover.With(kind, fmt.Errorf("%w: %s", errImplementerStop, result.Error))
		}
		return errImplementerStop
	}
	ledger := w.Ledger()
	if params.RunID != "" {
		ctx = metrics.WithScope(ctx, metrics.CallScope{RunID: params.RunID})
	}
	walked, walkErr := w.Walk(ctx, ledger, &notes, try)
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
		if errors.Is(lastRunErr, toolloop.ErrMaxTurns) || errors.Is(lastRunErr, toolloop.ErrNoSubmission) || errors.Is(lastRunErr, spec.ErrInvalidOutput) {
			details := map[string]any{DetailModel: model, DetailUnsubmitted: true, DetailRecentTools: feed.RecentTools(), "edits": result.Edits}
			if len(notes) > 0 {
				details[DetailNotes] = notes
			}
			reason := MaxTurnsAdvice
			if errors.Is(lastRunErr, toolloop.ErrNoSubmission) {
				reason = UnsubmittedText
			}
			if errors.Is(lastRunErr, spec.ErrInvalidOutput) {
				reason = lastRunErr.Error()
			}
			if result.Text != "" {
				reason = fmt.Sprintf(PartialReportFmt, result.Text)
				details[DetailPartialReport] = spill.Clip(result.Text, partialReportBytes)
			}
			if path := feed.Path(); path != "" {
				reason += fmt.Sprintf(ActivityLogFmt, path)
			}
			return adapter.ToolResult{Text: reason, Details: details, IsError: true}, nil
		}
		if lastRunErr != nil && errors.Is(walkErr, lastRunErr) {
			return adapter.ToolResult{}, lastRunErr
		}
	}
	entries, statusErr := git.Open(cwd).Status(ctx)
	changed := strings.TrimSpace(git.StatusText("", entries))
	switch {
	case statusErr != nil:
		changed = "unknown, as git status failed: " + TailRunes(statusErr.Error(), ErrorTailRunes)
	case changed == "":
		changed = NoWorkingTreeChanges
	}
	if walkErr != nil {
		if len(failures) == 0 {
			details := map[string]any{DetailNoModel: true}
			if len(notes) > 0 {
				details[DetailNotes] = notes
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
		details := map[string]any{DetailModel: model, "edits": result.Edits}
		if len(notes) > 0 {
			details[DetailNotes] = notes
		}
		return adapter.ToolResult{
			Text:    fmt.Sprintf(ImplementerFailedFmt, model, implementerFailureSummary(failures), next, feed.Path(), changed),
			Details: details,
			IsError: true,
		}, nil
	}
	details := map[string]any{DetailModel: model, "edits": result.Edits}
	if len(notes) > 0 {
		details[DetailNotes] = notes
	}
	report := strings.TrimSpace(result.Text)
	if run == "" {
		return adapter.ToolResult{
			Text:    fmt.Sprintf(LentDoneFmt, model, result.Edits, feed.Path(), report, changed, rules.Open(rules.OpenFmt, pass.Findings(ctx))),
			Details: details,
		}, nil
	}
	artifact, err := WriteWorkerArtifact(store, filepath.Join(run, "04_execute", "output"), string(spec.Implementer.Spec().Stage), fmt.Sprintf(ImplementArtifactFmt, model, report, changed))
	if err != nil {
		return adapter.ToolResult{}, err
	}
	host.AppendEntry(workflow.WorkerReceiptType, map[string]any{
		workerReceiptRunID: params.RunID,
		workerReceiptStage: string(spec.Implementer.Spec().Stage),
		DetailArtifact:     artifact,
		DetailModel:        model,
	})
	details[DetailArtifact] = artifact
	return adapter.ToolResult{
		Text:    fmt.Sprintf(ImplementationDoneFmt, model, result.Edits, artifact, feed.Path(), rules.Open(rules.OpenFmt, pass.Findings(ctx))+next),
		Details: details,
	}, nil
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

func (w *Worker) briefPlan(ctx context.Context, runID, plan, step string) string {
	brief, ok := spec.StepBrief(plan, step)
	if !ok {
		return plan
	}
	brief += fmt.Sprintf(StepBriefPlanFmt, w.deps.Store.ArtifactPath(runID, workflow.StagePlan))
	if w.RecentEvidence == nil {
		return brief
	}
	if evidence := w.RecentEvidence(ctx, runID); evidence != "" {
		brief += fmt.Sprintf(StepBriefEvidenceFmt, evidence)
	}
	return brief
}

func MemoryBlock(store *memory.Store, paths []string) string {
	if store == nil {
		return ""
	}
	block, _ := store.RenderFor(paths, memory.ModeWorker)
	return block.String()
}

func LoopTools(cwd string, store *memory.Store, env []string) []toolloop.Tool {
	tools := codegraphtools.LoopTools(cwd, env)
	if store != nil {
		tools = append(tools, memorytool.WorkerTools(store, cwd)...)
	}
	return tools
}

func ProjectPaths(root, markdown string) []string {
	out := make([]string, 0, projectPathLimit)
	seen := make(map[string]bool, projectPathLimit)
	for _, field := range strings.Fields(markdown) {
		token, _, _ := strings.Cut(strings.Trim(field, "`'\",.;:()[]*"), ":")
		if token == "" || len(token) > projectPathMaxLen || seen[token] || !filepath.IsLocal(token) {
			continue
		}
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(token))); err != nil || info.IsDir() {
			continue
		}
		seen[token] = true
		out = append(out, token)
		if len(out) >= projectPathLimit {
			break
		}
	}
	return out
}
