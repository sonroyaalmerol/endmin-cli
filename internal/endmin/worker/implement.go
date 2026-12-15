package worker

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/agycatalog"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/backend"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/skills"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

const (
	SummaryLimit          = 6144
	implementerAgyTimeout = 2410 * time.Second
	implementerTimeout    = 40 * time.Minute
	implementerMaxBuffer  = 64 * 1024 * 1024
	errorTailRunes        = 1500
)

var (
	implementerQuotaRe         = regexp.MustCompile(`(?i)\b(?:402|429|quota|rate[- ]limit|insufficient balance|resource[_ -]exhausted)\b`)
	implementerOverloadRe      = regexp.MustCompile(`(?i)\b(?:500|502|503|504|529)\b|\boverloaded\b|\boverload\b|\bserver[_ ]overloaded\b|\btemporarily unavailable\b|\bservice unavailable\b|\btry again later\b|\bcapacity\b`)
	implementerEditRe          = regexp.MustCompile(`(?i)write|edit|replace|create_file|patch`)
	implementerOverloadBackoff = []time.Duration{2 * time.Second, 5 * time.Second}
	errImplementerStop         = errors.New("implementer: stop")
)

type ImplementParams struct {
	Prompt string `json:"prompt"`
	RunID  string `json:"runId,omitempty"`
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
	Key    string
	Prompt string
	RunID  string
	Cwd    string
	Feed   *Feed
	Mount  *llm.Mount
}

func RunImplementer(ctx context.Context, runner Runner, cfg Config, client *llm.Client, in ImplementInput) (ImplementResult, error) {
	reg := cfg.Registry
	if reg == nil {
		reg = backend.NewRegistry(backend.Deps{
			Config:  cfg.Models,
			Secrets: cfg.Secrets,
		})
	}
	b, ref, err := reg.Resolve(in.Key)
	if err != nil {
		if reg.Policy().DisableAntigravity && modelconfig.IsAntigravity(in.Key) {
			return ImplementResult{}, agycatalog.ErrAntigravityDisabled
		}
		return ImplementResult{}, err
	}
	switch b.Kind() {
	case backend.KindAntigravity:
		return runAntigravityImplementer(ctx, runner, ref.ID, in.Prompt, in.Cwd, in.Feed)
	case backend.KindACP:
		return runACPImplementer(ctx, b, ref, in)
	default:
		return runLLMImplementer(ctx, client, ref, in.Prompt, in.Cwd, in.Feed, in.Mount, cfg.Models.ShellGuardConfig().Mode, cfg.Env)
	}
}

// runACPImplementer drives one unattended ACP worker turn through the backend,
// so acp models reach implementer parity with agy and api ones.
func runACPImplementer(ctx context.Context, b backend.Backend, ref ports.ModelRef, in ImplementInput) (ImplementResult, error) {
	res, err := b.ExecuteWorker(ctx, backend.WorkerRequest{
		Model:    ref.ID,
		Prompt:   in.Prompt,
		RunID:    in.RunID,
		Cwd:      in.Cwd,
		ReadOnly: false,
	})
	if err != nil {
		return ImplementResult{}, err
	}
	out := ImplementResult{Killed: res.Killed, Text: strings.TrimSpace(res.Text)}
	if in.Feed != nil && out.Text != "" {
		in.Feed.Add(clip(out.Text, errorTailRunes))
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

func modelRef(key string) (ports.ModelRef, error) {
	provider, id, ok := strings.Cut(key, "/")
	if !ok || provider == "" || id == "" {
		return ports.ModelRef{}, fmt.Errorf("%w: %q", llm.ErrInvalidRequest, key)
	}
	return ports.ModelRef{Provider: provider, ID: id}, nil
}

func runImplementerWithRetries(ctx context.Context, runner Runner, cfg Config, client *llm.Client, in ImplementInput) (ImplementResult, error) {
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

func runAntigravityImplementer(ctx context.Context, runner Runner, id, prompt, cwd string, feed *Feed) (ImplementResult, error) {
	col := &agyCollector{}
	var onLine func(string)
	if feed != nil {
		onLine = teeLines(col.line, JSONLines(NewAgyParser().Parse, feed))
	} else {
		onLine = col.line
	}
	schema, ok := pipeline.Lookup(pipeline.StageImplement)
	if !ok {
		return ImplementResult{}, pipeline.ErrUnknownStage
	}
	args := func(prompt string) []string {
		return []string{
			"--model", id,
			"--dangerously-skip-permissions",
			"--output-format", "stream-json",
			"--print-timeout", "2400s",
			"--print", prompt,
		}
	}
	output, result, err := RunAgyHandoff(ctx, runner, args, prompt, pipeline.StageImplement, schema, RunOpts{Cwd: cwd, Timeout: implementerAgyTimeout, MaxBuffer: implementerMaxBuffer}, onLine)
	if err != nil {
		return ImplementResult{}, err
	}
	out := ImplementResult{Killed: result.Killed, Edits: col.edits, Text: output.Markdown}
	if result.Code == 0 && !result.Killed {
		out.OK = true
		return out, nil
	}
	out.Error = strings.TrimSpace(result.Stderr)
	if out.Error == "" {
		if result.Killed {
			out.Error = ErrImplementerTimedOut
		} else {
			out.Error = ErrImplementerUnfinished
		}
	}
	out.Error = tailRunes(out.Error, errorTailRunes)
	return out, nil
}

func runLLMImplementer(ctx context.Context, client *llm.Client, ref ports.ModelRef, prompt, cwd string, feed *Feed, mount *llm.Mount, guard string, env []string) (ImplementResult, error) {
	if client == nil {
		return ImplementResult{}, llm.ErrNoClient
	}
	edits := 0
	loop := &llm.Loop{
		Client:       client,
		Model:        ref,
		Stage:        pipeline.StageImplement,
		SystemPrompt: ImplementerSystemPrompt,
		Prompt:       prompt,
		Workspace:    cwd,
		Mount:        mount,
		Tools:        implementerCodeTools(cwd, env),
		Builtins:     ImplementerBuiltins,
		Gate:         llm.AllowAll,
		Env:          env,
		ShellGuard:   guard,
		MaxTurns:     llm.DefaultMaxTurns,
		Deadline:     implementerTimeout,
		OnTool: func(name, arguments string) {
			if name == llm.WriteToolName || name == llm.EditToolName || name == llm.EditFileToolName {
				edits++
			}
			if feed != nil {
				feed.Add(Arrow + name + " " + clip(arguments, 120))
			}
		},
	}
	output, err := loop.Run(ctx)
	if err != nil {
		return ImplementResult{Edits: edits, Error: err.Error()}, err
	}
	return ImplementResult{OK: true, Edits: edits, Text: strings.TrimSpace(output.Markdown)}, nil
}

func tailRunes(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	return string(runes[len(runes)-n:])
}

type ImplementWorker struct {
	deps   Deps
	mu     sync.Mutex
	ledger *failover.Ledger
}

func NewImplementWorker(deps Deps) *ImplementWorker {
	return &ImplementWorker{deps: deps.withDefaults(), ledger: failover.NewLedger(nil)}
}

func (w *ImplementWorker) ClearSkipped() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ledger = failover.NewLedger(nil)
}

func (w *ImplementWorker) failoverLedger() *failover.Ledger {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ledger
}

func (w *ImplementWorker) walk(ctx context.Context, ledger *failover.Ledger, notes *[]string, try func(string) error) (string, error) {
	return failover.Walk(ctx, failover.WalkOptions{
		Slot:     string(role.Implementer),
		List:     w.deps.Config.Models.Chain(role.Implementer),
		Runnable: w.deps.runnable(ctx),
		Ledger:   ledger,
		Try:      try,
		OnSkip: func(model, reason string) {
			*notes = append(*notes, fmt.Sprintf("%s: %s", model, reason))
		},
	})
}

func (w *ImplementWorker) Execute(ctx context.Context, params ImplementParams, onUpdate Update) (ToolResult, error) {
	return w.execute(ctx, params, ImplementNextHint, onUpdate)
}

// Refine runs one implementation pass whose instructions are the review of the
// complete body of work, so cleanup never needs an open-ended implement loop.
func (w *ImplementWorker) Refine(ctx context.Context, params RefineParams, onUpdate Update) (ToolResult, error) {
	prompt := RefineInstructions
	if focus := strings.TrimSpace(params.Focus); focus != "" {
		prompt += fmt.Sprintf(RefineFocusFmt, focus)
	}
	return w.execute(ctx, ImplementParams{Prompt: prompt, RunID: params.RunID}, RefineNextHint, onUpdate)
}

func (w *ImplementWorker) execute(ctx context.Context, params ImplementParams, next string, onUpdate Update) (ToolResult, error) {
	host := w.deps.Host
	store := w.deps.Store
	runner := w.deps.Runner
	if params.RunID == "" {
		return ToolResult{}, errText(ErrImplementerStage)
	}
	if w.deps.Loop != nil && w.deps.Loop.Exhausted(params.RunID) {
		return ToolResult{Text: ReviewLoopStopText, IsError: true}, nil
	}
	run := store.RunDir(params.RunID)
	cwdNote, err := store.ReadFile(filepath.Join(run, "cwd.txt"))
	if err != nil {
		return ToolResult{}, err
	}
	cwd := host.Cwd()
	if strings.TrimSpace(string(cwdNote)) != cwd {
		return ToolResult{}, errText(ErrRunDifferentDir2)
	}
	taskBytes, err := store.ReadFile(filepath.Join(run, "task.md"))
	if err != nil {
		return ToolResult{}, err
	}
	plan := NoPlanFile
	if planBytes, err := store.ReadFile(filepath.Join(run, "03_plan", "output", "plan.md")); err == nil {
		plan = string(planBytes)
	}
	prompt := ImplementerPrompt(string(taskBytes), plan, params.Prompt)
	brief := strings.TrimSpace(string(taskBytes)) + "\n\n" + strings.TrimSpace(params.Prompt)
	skillSel, _ := w.deps.selectSkills(brief, cwd)
	prompt += skillText(skillSel, skills.AccessRead)
	var (
		model      string
		notes      []string
		failures   []implementerFailure
		feed       *Feed
		result     ImplementResult
		lastRunErr error
		lastLog    int64
	)
	try := func(candidate string) error {
		stamp := time.Now().UnixMilli()
		if stamp <= lastLog {
			stamp = lastLog + 1
		}
		lastLog = stamp
		logPath := filepath.Join(LogDirectory(w.deps.Store.AgentDir), fmt.Sprintf(ImplementLogFmt, stamp))
		feed = CreateFeed(host, w.deps.Widgets, fmt.Sprintf(ImplementerFeedLabelFmt, candidate), logPath, onUpdate)
		if note := skillNote(skillSel); note != "" {
			feed.Add(note)
		}
		for _, note := range notes {
			feed.Add(note)
		}
		model = candidate
		result, lastRunErr = runImplementerWithRetries(ctx, runner, w.deps.Config, w.deps.client(), ImplementInput{Key: candidate, RunID: params.RunID, Prompt: prompt, Cwd: cwd, Feed: feed, Mount: w.deps.mount(params.RunID)})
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
	walked, walkErr := w.walk(ctx, ledger, &notes, try)
	if walked != "" {
		model = walked
	}
	if walkErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			if lastRunErr != nil {
				return ToolResult{}, lastRunErr
			}
			return ToolResult{}, ctxErr
		}
		if lastRunErr != nil && errors.Is(lastRunErr, llm.ErrMaxTurns) {
			details := map[string]any{"model": model}
			if len(notes) > 0 {
				details["notes"] = notes
			}
			return ToolResult{Text: fmt.Sprintf(MaxTurnsAdviceFmt, llm.DefaultMaxTurns), Details: details, IsError: true}, nil
		}
		if lastRunErr != nil && errors.Is(walkErr, lastRunErr) {
			return ToolResult{}, lastRunErr
		}
	}
	status, err := runner.Run(ctx, "git", []string{"status", "--short"}, RunOpts{Cwd: cwd, Timeout: 5 * time.Second, MaxBuffer: 64 * 1024}, nil)
	if err != nil {
		return ToolResult{}, err
	}
	changed := strings.TrimSpace(status.Stdout)
	if changed == "" {
		changed = NoWorkingTreeChanges
	}
	if walkErr != nil {
		if len(failures) == 0 {
			details := map[string]any{}
			if len(notes) > 0 {
				details["notes"] = notes
			}
			return ToolResult{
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
		return ToolResult{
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
	artifact, err := WriteWorkerArtifact(store, filepath.Join(run, "04_execute", "output"), string(role.Implementer.Spec().Stage), fmt.Sprintf(ImplementArtifactFmt, model, report, changed))
	if err != nil {
		return ToolResult{}, err
	}
	host.AppendEntry(workflow.WorkerReceiptType, map[string]any{
		"runId":    params.RunID,
		"stage":    string(role.Implementer.Spec().Stage),
		"artifact": artifact,
		"model":    model,
	})
	return ToolResult{
		Text:    fmt.Sprintf(ImplementationDoneFmt, model, result.Edits, artifact, feed.Path(), report, changed, next),
		Details: details,
	}, nil
}
