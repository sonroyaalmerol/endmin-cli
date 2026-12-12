package worker

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/router"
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
	implementerRejectRe        = regexp.MustCompile(`(?i)\b400\b[^\n]*\binvalid params\b|\bdoes not support\b|\bmax[ _-]tokens\b|\bcontext length\b|\b403\b[^\n]*\bnot available on\b[^\n]*\bplan\b|\bmodel not found\b|\bunsupported\b`)
	implementerEditRe          = regexp.MustCompile(`(?i)write|edit|replace|create_file|patch`)
	implementerOverloadBackoff = []time.Duration{2 * time.Second, 5 * time.Second}
)

type ImplementParams struct {
	Prompt string `json:"prompt"`
	RunID  string `json:"runId,omitempty"`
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
	Cwd    string
	Feed   *Feed
	Mount  *llm.Mount
}

func RunImplementer(ctx context.Context, runner Runner, cfg Config, client *llm.Client, in ImplementInput) (ImplementResult, error) {
	if modelconfig.IsAntigravity(in.Key) {
		if cfg.NoAntigravity {
			return ImplementResult{}, availability.ErrAntigravityDisabled
		}
		return runAntigravityImplementer(ctx, runner, modelconfig.AntigravityID(in.Key), in.Prompt, in.Cwd, in.Feed)
	}
	ref, err := modelRef(in.Key)
	if err != nil {
		return ImplementResult{}, err
	}
	return runLLMImplementer(ctx, client, ref, in.Prompt, in.Cwd, in.Feed, in.Mount, cfg.Models.ShellGuardConfig().Mode, cfg.Env)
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

func withoutSkippedModels(inv inventory.Set, skipped map[string]bool) inventory.Set {
	if len(skipped) == 0 {
		return inv
	}
	inv.Worker = slices.DeleteFunc(slices.Clone(inv.Worker), func(model ports.Model) bool {
		return skipped[model.Key()]
	})
	inv.Agy = slices.DeleteFunc(slices.Clone(inv.Agy), func(model ports.Model) bool {
		return skipped[model.Key()]
	})
	return inv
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

func skipForError(w *ImplementWorker, model string, err error) bool {
	if errors.Is(err, llm.ErrAuth) || errors.Is(err, llm.ErrNoKey) {
		w.skipProvider(availability.ProviderOf(model))
		return true
	}
	var httpErr *llm.HTTPError
	if errors.As(err, &httpErr) && httpErr.Status == http.StatusTooManyRequests {
		w.skipModel(model)
		return true
	}
	return false
}

func tailRunes(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	return string(runes[len(runes)-n:])
}

type ImplementWorker struct {
	deps          Deps
	mu            sync.Mutex
	skipped       map[string]bool
	skippedModels map[string]bool
}

func NewImplementWorker(deps Deps) *ImplementWorker {
	return &ImplementWorker{deps: deps.withDefaults(), skipped: map[string]bool{}, skippedModels: map[string]bool{}}
}

func (w *ImplementWorker) skipSet() map[string]bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string]bool, len(w.skipped))
	maps.Copy(out, w.skipped)
	return out
}

func (w *ImplementWorker) ClearSkipped() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.skipped = map[string]bool{}
	w.skippedModels = map[string]bool{}
}

func (w *ImplementWorker) modelSkipSet() map[string]bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string]bool, len(w.skippedModels))
	maps.Copy(out, w.skippedModels)
	return out
}

func (w *ImplementWorker) skipModel(model string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.skippedModels[model] = true
}

func (w *ImplementWorker) skipProvider(provider string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.skipped[provider] = true
}

func (w *ImplementWorker) geminiReading(ctx context.Context) (availability.Reading, error) {
	return w.deps.geminiReading(ctx)
}

func (w *ImplementWorker) geminiCheck(ctx context.Context) (availability.Availability, error) {
	r, err := w.geminiReading(ctx)
	return r.Availability, err
}

func (w *ImplementWorker) Execute(ctx context.Context, params ImplementParams, onUpdate Update) (ToolResult, error) {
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
	skipped := w.skipSet()
	cfg := w.deps.Config.Models
	inv := w.deps.inventory(ctx)
	prompt := router.ImplementerPrompt(string(taskBytes), plan, params.Prompt)
	chain, missing := inv.Candidates(role.Implementer, cfg.Chain(role.Implementer))
	if missing != nil {
		chain = nil
	}
	meter := availability.NewMeter(host, w.deps.Doer, w.deps.Endpoints, w.geminiReading)
	pick := router.PickOptions{Meter: meter}
	brief := strings.TrimSpace(string(taskBytes)) + "\n\n" + strings.TrimSpace(params.Prompt)
	skillSel, _ := w.deps.selectSkills(ctx, role.Implementer.Spec().RouterStage, brief, cwd)
	prompt += skillText(skillSel, skills.AccessRead)
	var routed routeTask
	var decision router.Decision
	routerDecided := false
	if w.deps.routingEnabled() {
		routed = w.deps.routeTask(params.RunID, role.Implementer.Spec().RouterStage, brief, chain)
		pick = router.PickOptions{
			Stage:  role.Implementer.Spec().RouterStage,
			Prompt: brief,
			Demote: routed.exclude,
			Meter:  meter,
			Router: func(ctx context.Context, _, text string, keys []string) router.Decision {
				if !routerDecided {
					decision = routed.decide(ctx, w.deps, meter, text, keys)
					routerDecided = true
				}
				return decision
			},
		}
	}
	pickModel := func() (router.ImplementerChoice, error) {
		filtered := withoutSkippedModels(inv, w.modelSkipSet())
		return router.PickImplementerWith(ctx, cfg, filtered, host, w.deps.Doer, w.deps.Endpoints, skipped, w.geminiCheck, pick)
	}
	choice, err := pickModel()
	if err != nil {
		return ToolResult{}, err
	}
	var (
		model       string
		picked      []string
		routerNotes []string
		failures    []implementerFailure
		feed        *Feed
		result      ImplementResult
	)
	suffix := ""
	var lastLog int64
	for attempts := 0; ; attempts++ {
		if choice.Model == "" {
			if len(failures) > 0 {
				break
			}
			details := map[string]any{"notes": choice.Notes}
			if routed.key != "" {
				details["router"] = routed.notes(decision)
			}
			return ToolResult{
				Text:    fmt.Sprintf(NoImplementationModelFmt, strings.Join(choice.Notes, "; ")),
				Details: details,
				IsError: true,
			}, nil
		}
		if attempts >= len(chain) {
			break
		}
		model = choice.Model
		picked = choice.Notes
		if routed.key != "" {
			picked = choice.Notes[len(decision.Notes):]
		}
		if attempts == 0 && routed.key != "" {
			routerNotes = append(routed.notes(decision), picked...)
			suffix = routerSuffix(routerNotes)
		}
		if routed.key != "" {
			routed.record(w.deps, model)
		}
		stamp := time.Now().UnixMilli()
		if stamp <= lastLog {
			stamp = lastLog + 1
		}
		lastLog = stamp
		logPath := filepath.Join(LogDirectory(w.deps.Store.AgentDir), fmt.Sprintf(ImplementLogFmt, stamp))
		feed = CreateFeed(host, w.deps.Widgets, fmt.Sprintf(ImplementerFeedLabelFmt, model), logPath, onUpdate)
		if note := skillNote(skillSel); note != "" {
			feed.Add(note)
		}
		if attempts == 0 && routed.key != "" {
			for _, note := range routerNotes {
				feed.Add(note)
			}
		} else {
			for _, note := range picked {
				feed.Add(note)
			}
		}
		var runErr error
		result, runErr = runImplementerWithRetries(ctx, runner, w.deps.Config, w.deps.client(), ImplementInput{Key: model, Prompt: prompt, Cwd: cwd, Feed: feed, Mount: w.deps.mount(params.RunID)})
		feed.Finish(implementFeedSummary(result, runErr))
		if runErr != nil {
			failures = append(failures, implementerFailure{model: model, err: runErr.Error()})
			if ctx.Err() == nil && skipForError(w, model, runErr) {
				choice, err = pickModel()
				if err != nil {
					return ToolResult{}, err
				}
				continue
			}
			return ToolResult{}, runErr
		}
		if result.OK {
			break
		}
		failures = append(failures, implementerFailure{model: model, err: result.Error})
		if ctx.Err() == nil && !result.Killed && result.Edits == 0 && !implementerQuotaRe.MatchString(result.Error) && (implementerRejectRe.MatchString(result.Error) || implementerOverloadRe.MatchString(result.Error)) {
			w.skipModel(model)
			choice, err = pickModel()
			if err != nil {
				return ToolResult{}, err
			}
			continue
		}
		break
	}
	status, err := runner.Run(ctx, "git", []string{"status", "--short"}, RunOpts{Cwd: cwd, Timeout: 5 * time.Second, MaxBuffer: 64 * 1024}, nil)
	if err != nil {
		return ToolResult{}, err
	}
	changed := strings.TrimSpace(status.Stdout)
	if changed == "" {
		changed = NoWorkingTreeChanges
	}
	details := map[string]any{"model": model, "edits": result.Edits}
	if routed.key != "" {
		details["router"] = routerNotes
	} else if len(picked) > 0 {
		details["notes"] = picked
	}
	if !result.OK {
		if ctx.Err() == nil && !result.Killed && implementerQuotaRe.MatchString(result.Error) {
			w.skipProvider(availability.ProviderOf(model))
		}
		next := ""
		if w.skipSet()[availability.ProviderOf(model)] {
			next = ProviderSkippedNote
		}
		return ToolResult{
			Text:    fmt.Sprintf(ImplementerFailedFmt, model, implementerFailureSummary(failures), next, feed.Path(), changed) + suffix,
			Details: details,
			IsError: true,
		}, nil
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
		Text:    fmt.Sprintf(ImplementationDoneFmt, model, result.Edits, artifact, feed.Path(), report, changed) + suffix,
		Details: details,
	}, nil
}
