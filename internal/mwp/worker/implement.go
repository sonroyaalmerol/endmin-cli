package worker

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/availability"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/inventory"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/modelconfig"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/router"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/skills"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/workflow"
)

const (
	SummaryLimit          = 6144
	implementerAgyTimeout = 2410 * time.Second
	implementerPiTimeout  = 40 * time.Minute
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

func RunImplementer(ctx context.Context, runner Runner, cfg Config, agentDir, model, prompt, cwd string, feed *Feed) (ImplementResult, error) {
	if modelconfig.IsAntigravity(model) {
		return runAntigravityImplementer(ctx, runner, modelconfig.AntigravityID(model), prompt, cwd, feed)
	}
	return runPiImplementer(ctx, runner, cfg, agentDir, model, prompt, cwd, feed)
}

func runImplementerWithRetries(ctx context.Context, runner Runner, cfg Config, agentDir, model, prompt, cwd string, feed *Feed) (ImplementResult, error) {
	result, err := RunImplementer(ctx, runner, cfg, agentDir, model, prompt, cwd, feed)
	for retry := range 2 {
		if err != nil || result.OK || result.Killed || result.Edits != 0 || ctx.Err() != nil || implementerQuotaRe.MatchString(result.Error) || !implementerOverloadRe.MatchString(result.Error) {
			break
		}
		var delay time.Duration
		if retry < len(implementerOverloadBackoff) {
			delay = implementerOverloadBackoff[retry]
		}
		if feed != nil {
			feed.Add(fmt.Sprintf(ImplementerOverloadRetryFmt, model, delay))
		}
		if !waitImplementerRetry(ctx, delay) {
			break
		}
		result, err = RunImplementer(ctx, runner, cfg, agentDir, model, prompt, cwd, feed)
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
	inv.Pi = slices.DeleteFunc(slices.Clone(inv.Pi), func(model ports.Model) bool {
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
	args := []string{
		"--model", id,
		"--dangerously-skip-permissions",
		"--output-format", "stream-json",
		"--print-timeout", "2400s",
		"--print", prompt,
	}
	result, err := runner.Run(ctx, "agy", args, RunOpts{Cwd: cwd, Timeout: implementerAgyTimeout, MaxBuffer: implementerMaxBuffer}, onLine)
	if err != nil {
		return ImplementResult{}, err
	}
	col.fromStdout(result.Stdout)
	text := strings.TrimSpace(str(col.final["response"]))
	ok := !result.Killed && result.Code == 0 && col.final != nil && col.final["status"] == "SUCCESS" && text != ""
	out := ImplementResult{OK: ok, Killed: result.Killed, Edits: col.edits, Text: text}
	if ok {
		return out, nil
	}
	out.Error = str(col.final["short_error"])
	if out.Error == "" {
		out.Error = tailRunes(strings.TrimSpace(result.Stderr), errorTailRunes)
	}
	if out.Error == "" {
		if result.Killed {
			out.Error = ErrImplementerTimedOut
		} else {
			out.Error = ErrImplementerUnfinished
		}
	}
	return out, nil
}

func runPiImplementer(ctx context.Context, runner Runner, cfg Config, agentDir, model, prompt, cwd string, feed *Feed) (ImplementResult, error) {
	config, err := os.MkdirTemp("", ImplementConfigPrefix)
	if err != nil {
		return ImplementResult{}, err
	}
	defer func() {
		if err := os.RemoveAll(config); err != nil {
			return
		}
	}()
	piDir := cfg.piAgentDir(agentDir)
	if err := writePiConfig(config, piDir, ImplementerSettingsJSON); err != nil {
		return ImplementResult{}, err
	}
	args := []string{"--agent-dir", config, "--no-approve", "--no-extensions"}
	args = append(args, providerExtension(model, cfg.ollamaExtension(piDir))...)
	limits, env := cfg.limitsArgs(piDir, model)
	args = append(args, limits...)
	args = append(args,
		"--no-mcp", "--no-skills", "--no-prompt-templates", "--no-session",
		"--tools", ImplementerTools, "--model", model, "--thinking", "medium",
		"--mode", "json", "--print", prompt,
	)
	col := newPiCollector(nil)
	var onLine func(string)
	if feed != nil {
		onLine = teeLines(col.line, JSONLines(PiEventLines, feed))
	} else {
		onLine = col.line
	}
	result, err := runner.Run(ctx, cfg.piBinary(), args, RunOpts{Env: env, Cwd: cwd, Timeout: implementerPiTimeout, MaxBuffer: implementerMaxBuffer}, onLine)
	if err != nil {
		return ImplementResult{}, err
	}
	col.fromStdout(result.Stdout)
	message := col.message
	text := strings.TrimSpace(strings.Join(textBlocks(message["content"]), "\n"))
	ok := !result.Killed && result.Code == 0 && message != nil && message["stopReason"] == "stop" && text != ""
	out := ImplementResult{OK: ok, Killed: result.Killed, Edits: col.edits, Text: text}
	if ok {
		return out, nil
	}
	out.Error = str(message["errorMessage"])
	if out.Error == "" {
		out.Error = tailRunes(strings.TrimSpace(result.Stderr), errorTailRunes)
	}
	if out.Error == "" {
		if result.Killed {
			out.Error = ErrImplementerTimedOut
		} else {
			out.Error = ErrImplementerUnfinished
		}
	}
	return out, nil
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
	return GeminiReading(ctx, w.deps.Runner)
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
	run := store.RunDir(params.RunID)
	cwdNote, err := os.ReadFile(filepath.Join(run, "cwd.txt"))
	if err != nil {
		return ToolResult{}, err
	}
	cwd := host.Session().Cwd()
	if strings.TrimSpace(string(cwdNote)) != cwd {
		return ToolResult{}, errText(ErrRunDifferentDir2)
	}
	taskBytes, err := os.ReadFile(filepath.Join(run, "task.md"))
	if err != nil {
		return ToolResult{}, err
	}
	plan := NoPlanFile
	if planBytes, err := os.ReadFile(filepath.Join(run, "03_plan", "output", "plan.md")); err == nil {
		plan = string(planBytes)
	}
	skipped := w.skipSet()
	cfg := w.deps.Config.Models
	inv := w.deps.inventory(ctx)
	prompt := router.ImplementerPrompt(string(taskBytes), plan, params.Prompt)
	chain, missing := inv.ImplementerCandidates(cfg.Implementers)
	if missing != nil {
		chain = nil
	}
	meter := availability.NewMeter(host.Models(), w.deps.Doer, w.deps.Endpoints, w.geminiReading)
	pick := router.PickOptions{Meter: meter}
	brief := strings.TrimSpace(string(taskBytes)) + "\n\n" + strings.TrimSpace(params.Prompt)
	skillSel, _ := w.deps.selectSkills(ctx, RouterStageExecute, brief, cwd)
	prompt += skillText(skillSel, skills.AccessRead)
	var routed routeTask
	var decision router.Decision
	routerDecided := false
	if w.deps.routingEnabled() {
		routed = w.deps.routeTask(params.RunID, RouterStageExecute, brief, chain)
		pick = router.PickOptions{
			Stage:  RouterStageExecute,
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
		return router.PickImplementerWith(ctx, cfg, filtered, host.Models(), w.deps.Doer, w.deps.Endpoints, skipped, w.geminiCheck, pick)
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
		logPath := filepath.Join(run, "04_execute", "output", fmt.Sprintf(ImplementLogFmt, stamp))
		feed = CreateFeed(host.UI(), w.deps.Widgets, fmt.Sprintf(ImplementerFeedLabelFmt, model), logPath, onUpdate)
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
		result, runErr = runImplementerWithRetries(ctx, runner, w.deps.Config, store.AgentDir, model, prompt, cwd, feed)
		feed.Finish(FeedDone)
		if runErr != nil {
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
	artifact, err := WriteWorkerArtifact(filepath.Join(run, "04_execute", "output"), ImplementStage, fmt.Sprintf(ImplementArtifactFmt, model, report, changed))
	if err != nil {
		return ToolResult{}, err
	}
	host.Session().AppendEntry(workflow.WorkerReceiptType, map[string]any{
		"runId":    params.RunID,
		"stage":    ImplementStage,
		"artifact": artifact,
		"model":    model,
	})
	return ToolResult{
		Text:    fmt.Sprintf(ImplementationDoneFmt, model, result.Edits, artifact, feed.Path(), report, changed) + suffix,
		Details: details,
	}, nil
}
