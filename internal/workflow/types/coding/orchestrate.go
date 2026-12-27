package coding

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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/ignore"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	otelmetrics "github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics/otel"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
	codegraphtools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
	memorytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/discovery"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/implement"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/rules"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/workers"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

const (
	reviewTimeout = 175 * time.Second
	// A reviewer reads its diff and handoff from the run, so it pulls only
	// what it needs and no backend cuts a long prompt.
	reviewDiffNote    = "review-diff.patch"
	reviewHandoffNote = "review-handoff.md"
	reviewMaxBuffer   = 8 * 1024 * 1024
	diagnosticBytes   = 1024
	scoutOutputBytes  = 8192
	unmanagedNote     = "02_implement"
	findingsName      = "findings"
)

var errStageAttempt = errors.New("worker stage attempt failed")

// failedAttempt is a worker's failure that another model may not have; nil for
// any other. It keeps the provider's words, which say when its quota resets.
func failedAttempt(result adapter.Result) error {
	text := firstNonEmpty(strings.TrimSpace(result.Stderr), strings.TrimSpace(result.Stdout))
	kind := failover.ClassifyText(text)
	if kind == failover.None {
		return nil
	}
	return failover.With(kind, fmt.Errorf("%w: %s", errStageAttempt, text))
}

type WorkerConfig = implement.Config

func modelRef(key string) (spec.ModelRef, error) {
	provider, id, ok := strings.Cut(key, "/")
	if !ok || provider == "" || id == "" {
		return spec.ModelRef{}, fmt.Errorf("%w: %q", llm.ErrInvalidRequest, key)
	}
	return spec.ModelRef{Provider: provider, ID: id}, nil
}

type Deps struct {
	Host   spec.Host
	Runner adapter.Runner
	Agy    *spec.AgyCatalog
	Doer   llm.Doer
	Store  workflow.Store
	Config WorkerConfig
	// Monitor shows the workers; the engine shares one between them.
	Monitor  *worker.Monitor
	LLM      *llm.Client
	Registry *agent.BackendRegistry
	// Memory is the persistent memory store. Workers only ever read it: a
	// delegated pass must never curate memory on its own.
	Memory *memory.Store

	rules     *rules.RuleBook
	discovery *discovery.Cache
}

type DiscoverParams struct {
	Prompt      string   `json:"prompt"`
	Model       string   `json:"model,omitempty"`
	Stage       string   `json:"stage,omitempty"`
	RunID       string   `json:"runId,omitempty"`
	ReviewPaths []string `json:"reviewPaths,omitempty"`
	Evidence    string   `json:"-"`
	// Verify is set when the harness, not a model, asks the reviewer to
	// verify an Execute handoff before it is accepted.
	Verify *VerifyInput `json:"-"`
}

// VerifyInput holds a pass report or final handoff and the run diff, including new files.
type VerifyInput struct {
	Pass    bool
	Handoff string
	Diff    string
}

type DiscoverWorker struct {
	deps     Deps
	mu       sync.Mutex
	awaiting map[spec.Role]bool
	skipLedger
	treeKey func(context.Context, string, string) string
}

func NewDiscoverWorker(deps Deps) *DiscoverWorker {
	return &DiscoverWorker{deps: deps.withDefaults(), awaiting: map[spec.Role]bool{}, skipLedger: newSkipLedger()}
}

func (d Deps) withDefaults() Deps {
	if d.Monitor == nil {
		d.Monitor = worker.NewMonitor(d.Host, d.Store.AgentDir)
	}
	if d.Agy == nil {
		d.Agy = NewAgyCatalog(d.Runner)
	}
	if d.rules == nil {
		d.rules = rules.New(d.Runner)
	}
	if d.discovery == nil {
		d.discovery = discovery.New()
	}
	return d
}

func (d Deps) mount(runID string) *toolloop.Mount {
	if d.Store.FS == nil || !workflow.ValidRunID(runID) {
		return nil
	}
	sub, err := fs.Sub(d.Store.FS, "runs/"+runID)
	if err != nil {
		return nil
	}
	return toolloop.WithMount(d.Store.RunDir(runID), sub)
}

func (d Deps) client() *llm.Client {
	if d.LLM != nil {
		return d.LLM
	}
	client := llm.NewClient(d.Config.ModelConfig(), llm.KeyResolver{Providers: d.Config.ModelConfig().Providers, AgentDir: d.Store.AgentDir, Secrets: d.Config.Secrets}, d.Doer, d.Config.ToModel)
	client.Metrics = d.Config.Metrics
	if source, ok := d.Config.Secrets.(llm.AccountSource); ok {
		client.Accounts = source
	}
	return client
}

func NewAgyCatalog(runner adapter.Runner) *spec.AgyCatalog {
	return spec.NewAgyCatalog(CommandRunner(runner))
}

const commandMaxBuffer = 1 << 20

func CommandRunner(runner adapter.Runner) spec.CommandRunner {
	if runner == nil {
		return nil
	}
	return spec.CommandFunc(func(ctx context.Context, name string, args []string) (spec.CommandOutput, error) {
		result, err := runner.Run(ctx, name, args, adapter.RunOpts{Timeout: spec.AgyModelsTimeout, MaxBuffer: commandMaxBuffer}, nil)
		if err != nil {
			return spec.CommandOutput{}, err
		}
		if result.Killed {
			return spec.CommandOutput{}, fmt.Errorf("%s %s: timed out", name, strings.Join(args, " "))
		}
		return spec.CommandOutput{Stdout: result.Stdout, Stderr: result.Stderr, Code: result.Code}, nil
	})
}

func (d Deps) registry() *agent.BackendRegistry {
	if d.Registry != nil {
		return d.Registry
	}
	if d.Config.Registry != nil {
		return d.Config.Registry
	}
	agentDir := ""
	if d.Store.FS != nil {
		agentDir = d.Store.AgentDir
	}
	return agent.NewBackendRegistry(agent.BackendDeps{
		Config:   d.Config.ModelConfig(),
		AgentDir: agentDir,
		Secrets:  d.Config.Secrets,
		Doer:     d.Doer,
	})
}

func (d Deps) inventory(ctx context.Context) failover.ModelSet {
	workerModels, workerErr := workers.WorkerModels(ctx, d.Config.ModelConfig(), d.Store.AgentDir, d.Config.Secrets)
	var agy []spec.Model
	var agyErr error
	if d.registry().Policy().DisableAntigravity {
		agyErr = spec.ErrAntigravityDisabled
	} else {
		agy, agyErr = d.Agy.Models(ctx)
	}
	workerModels = slices.DeleteFunc(workerModels, func(model spec.Model) bool {
		return d.Config.ModelConfig().Excluded(model.Provider)
	})
	if d.registry().Policy().DisableAntigravity || d.Config.ModelConfig().Excluded(spec.DriverProvider) {
		agy = nil
	}
	return failover.NewModelSet(workerModels, workerErr, agy, agyErr)
}

func (d Deps) runnable(ctx context.Context) failover.Runnable {
	return d.registry().Runnable(ctx)
}

func (w *DiscoverWorker) ClearAwaiting() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.awaiting = map[spec.Role]bool{}
}

func (w *DiscoverWorker) isAwaiting(r spec.Role) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.awaiting[r]
}

func (w *DiscoverWorker) addAwaiting(r spec.Role) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.awaiting[r] = true
}

func lead(key string, keys []string) []string {
	out := make([]string, 0, len(keys)+1)
	out = append(out, key)
	for _, k := range keys {
		if k != key {
			out = append(out, k)
		}
	}
	return out
}

func (w *DiscoverWorker) BrowseLogs(ctx context.Context) error {
	return w.deps.Monitor.BrowseLogs(ctx)
}

func (w *DiscoverWorker) Execute(ctx context.Context, params DiscoverParams, onUpdate adapter.Update) (adapter.ToolResult, error) {
	host := w.deps.Host
	store := w.deps.Store
	cwd := host.Cwd()
	stage := params.Stage
	runID := params.RunID
	reviewPaths := params.ReviewPaths

	if (stage == string(spec.Reviewer.Spec().Stage) && runID == "") || (runID != "" && (stage == "" || !workflow.ValidRunID(runID))) {
		return adapter.ToolResult{}, errors.New(ErrDiscoverRunID)
	}
	cfg := w.deps.Config.ModelConfig()
	inv := w.deps.inventory(ctx)
	requested := ""
	if params.Model != "" {
		model, err := inv.Resolve(params.Model)
		if err != nil {
			return adapter.ToolResult{}, err
		}
		requested = model.Key()
	}
	research := workers.ResearchModel(cfg, requested)
	workerRole := spec.Reviewer
	if stage == string(spec.Scout.Spec().Stage) || stage == "" && (requested != "" && research || requested == "" && len(reviewPaths) == 0) {
		workerRole = spec.Scout
	}
	if stage != "" && requested != "" && (workerRole == spec.Scout) != research {
		return adapter.ToolResult{}, errors.New(workers.DiscoverModelChoiceText(cfg))
	}
	if w.isAwaiting(workerRole) {
		return adapter.ToolResult{}, errors.New(ErrWaitForUser)
	}

	current := host.Current()
	chain := cfg.ChainFor(workerRole, current)
	if params.Verify != nil && params.Verify.Pass {
		primary := current.ModelKey()
		chain = slices.DeleteFunc(slices.Clone(chain), func(key string) bool { return key == primary })
		if len(chain) == 0 {
			return adapter.ToolResult{}, errors.New(ErrPassReviewerSameAsPrimary)
		}
	}
	if requested != "" {
		chain = lead(requested, chain)
	}

	workspace := store.Workspace()
	run := ""
	if runID != "" {
		run = store.RunDir(runID)
	}
	managed := false
	if run != "" {
		_, err := store.ReadFile(filepath.Join(run, "state.json"))
		switch {
		case err == nil:
			managed = true
		case errors.Is(err, os.ErrNotExist):
		default:
			return adapter.ToolResult{}, err
		}
	}

	reviewFiles := make(map[string]string, 2)
	base := fmt.Sprintf(BaseTaskFmt, params.Prompt)
	if stage != "" {
		contract, err := store.ReadFile(filepath.Join(workspace, "workers", stage+".md"))
		if err != nil {
			return adapter.ToolResult{}, err
		}
		base += fmt.Sprintf(StageContractFmt, string(contract))
		if run != "" {
			cwdNote, err := store.ReadFile(filepath.Join(run, "cwd.txt"))
			if err != nil {
				return adapter.ToolResult{}, err
			}
			if string(cwdNote) != cwd {
				return adapter.ToolResult{}, errors.New(ErrRunDifferentDir)
			}
			if stage == string(spec.Reviewer.Spec().Stage) {
				note := filepath.Join(run, unmanagedNote, "output", "change.md")
				if managed {
					note = store.ArtifactPath(runID, workflow.StageExecute)
				}
				var changeNote string
				if params.Verify != nil {
					changeNote = params.Verify.Handoff
				} else if changeNote, err = ReadChangeNote(store, note); err != nil {
					return adapter.ToolResult{}, err
				}
				if !workflow.ValidRunID(runID) {
					base += fmt.Sprintf(ImplementationHandoffFmt, changeNote)
				} else {
					if params.Verify != nil {
						if note, err = store.WriteNote(runID, reviewHandoffNote, changeNote); err != nil {
							return adapter.ToolResult{}, err
						}
					}
					reviewFiles[note] = changeNote
					base += fmt.Sprintf(HandoffFileFmt, note)
				}
			}
		}
	}

	var (
		diff          string
		notes         []string
		attemptErr    error
		selected      string
		modelID       string
		workerName    string
		useReviewer   bool
		committedOnly bool
		feed          *worker.Feed
		result        adapter.Result
		handoff       *spec.StageOutput
	)
	if params.Verify != nil {
		diff = params.Verify.Diff
	}
	buildTask := func() (string, error) {
		built := base
		if block := w.memoryBlock(reviewPaths); block != "" {
			built += "\n\n" + block
		}
		if workerRole == spec.Reviewer {
			built = AppendReviewEvidence(built, params.Evidence)
		}
		switch {
		case committedOnly:
			built += CommittedOnlyNote
		case stage == string(spec.Reviewer.Spec().Stage) || (workerRole == spec.Reviewer && len(reviewPaths) > 0):
			if diff == "" {
				var err error
				diff, err = ReviewDiff(ctx, w.deps.Runner, cwd, reviewPaths)
				if err != nil {
					return "", err
				}
			}
			if !workflow.ValidRunID(runID) {
				built += fmt.Sprintf(ScopedDiffReviewFmt, diff)
				break
			}
			path, err := store.WriteNote(runID, reviewDiffNote, diff)
			if err != nil {
				return "", err
			}
			reviewFiles[path] = diff
			built += fmt.Sprintf(ScopedDiffFileReviewFmt, len(diff), path, strings.Join(diffFiles(diff), "\n"))
		}
		return built, nil
	}
	// A pass is not settled without a verdict, so a reviewer out of time makes
	// way for the next one.
	outOfTime := func() error {
		if params.Verify == nil || !result.Killed || ctx.Err() != nil {
			return nil
		}
		return failover.With(failover.TimedOut, errStageAttempt)
	}
	try := func(candidate string) error {
		reg := w.deps.registry()
		b, ref, resolveErr := reg.Resolve(candidate)
		selected = candidate
		kind := agent.KindAPI
		if resolveErr == nil {
			kind = b.Kind()
		}
		modelID = spec.AntigravityID(candidate)
		useReviewer = workerRole == spec.Reviewer && resolveErr == nil && kind != agent.KindACP
		committedOnly = useReviewer && stage == "" && len(reviewPaths) == 0
		workerName = WorkerAntigravity
		switch {
		case workerRole == spec.Scout:
			workerName = WorkerDiscovery
		case useReviewer:
			workerName = workers.ReviewerWorkerName(candidate)
		}
		task, err := buildTask()
		if err != nil {
			return err
		}
		feed = w.deps.Monitor.Start(workerRole, candidate, onUpdate, notes...)
		handoff = nil
		if workerRole == spec.Scout && kind != agent.KindACP || useReviewer {
			ref, refErr := modelRef(candidate)
			if refErr != nil {
				feed.Finish(feedSummary(refErr, result))
				return refErr
			}
			var scoutOutput *spec.StageOutput
			result, scoutOutput, err = RunScout(ctx, w.deps.Runner, w.deps.Config, ScoutParams{
				Client:      w.deps.client(),
				Model:       ref,
				Task:        task,
				Cwd:         cwd,
				Diff:        diff,
				Review:      workerRole == spec.Reviewer,
				Feed:        feed,
				Mount:       w.deps.mount(runID),
				reviewFiles: reviewFiles,
				discovery:   w.deps.discovery,
			})
			handoff = scoutOutput
		} else {
			if resolveErr != nil {
				feed.Finish(worker.Failure(""))
				return failover.With(failover.Unavailable, resolveErr)
			}
			if kind == agent.KindACP {
				if params.Verify != nil {
					task += ACPVerdictFormat
				}
				workerResult, workerErr := b.ExecuteWorker(ctx, agent.WorkerRequest{
					Model:    ref.ID,
					Prompt:   task + worker.AgentGuidance(feed, task),
					RunID:    runID,
					Cwd:      cwd,
					Stdin:    "",
					Timeout:  reviewTimeout,
					ReadOnly: true,
					Gate:     w.deps.Config.ToModel,
				})
				result = adapter.Result{Stdout: workerResult.Stdout, Stderr: workerResult.Stderr, Code: workerResult.Code, Killed: workerResult.Killed, Truncated: workerResult.Truncated}
				err = workerErr
				attemptErr = err
				feed.Finish(feedSummary(err, result))
				if late := outOfTime(); late != nil {
					return late
				}
				if err != nil {
					return err
				}
				if result.Code != 0 && !result.Killed {
					if failed := failedAttempt(result); failed != nil {
						return failed
					}
				}
				return nil
			}
			feed.Finish(worker.Failure(""))
			return failover.With(failover.Unavailable, fmt.Errorf("no reviewer runs on a %s model", kind))
		}
		attemptErr = err
		feed.Finish(feedSummary(err, result))
		if err != nil {
			return err
		}
		if late := outOfTime(); late != nil {
			return late
		}
		if result.Code != 0 && !result.Killed && handoff == nil {
			if failed := failedAttempt(result); failed != nil {
				return failed
			}
		}
		return nil
	}
	if runID != "" {
		ctx = metrics.WithScope(ctx, metrics.CallScope{RunID: runID})
	}
	walked, walkErr := failover.Walk(ctx, failover.WalkOptions{
		Slot:     string(workerRole),
		List:     chain,
		Runnable: w.deps.runnable(ctx),
		Ledger:   w.failoverLedger(),
		Metrics:  w.deps.Config.Metrics,
		Try:      try,
		OnSkip: func(model, reason string) {
			notes = append(notes, fmt.Sprintf("%s: %s", model, reason))
		},
	})
	if walkErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			if attemptErr != nil {
				return adapter.ToolResult{}, attemptErr
			}
			return adapter.ToolResult{}, ctxErr
		}
		var exhausted *failover.ExhaustedError
		if !errors.As(walkErr, &exhausted) {
			return adapter.ToolResult{}, walkErr
		}
		w.addAwaiting(workerRole)
		details := map[string]any{}
		if len(notes) > 0 {
			details["notes"] = notes
		}
		return adapter.ToolResult{
			Text:    fmt.Sprintf(NoRoleModelFmt, workerRole, strings.Join(notes, "; ")),
			Details: details,
			IsError: true,
		}, nil
	}
	selected = walked
	modelID = spec.AntigravityID(selected)

	stdout := strings.TrimSpace(result.Stdout)
	stderr := strings.TrimSpace(result.Stderr)
	code := result.Code
	if handoff != nil {
		stdout = strings.TrimSpace(handoff.Markdown)
		stderr = ""
		code = 0
	}
	reviewStop := false
	if workerRole == spec.Reviewer && stage == string(spec.Reviewer.Spec().Stage) && handoff != nil && params.Verify == nil && handoff.Outcome == spec.OutcomeChanges {
		reviewStop = w.recordReview(ctx, runID, stdout, diff)
	}

	details := map[string]any{"model": modelID, "exitCode": code}
	if handoff != nil {
		details["outcome"] = handoff.Outcome
	} else if params.Verify != nil && code == 0 && !result.Killed && !result.Truncated {
		// ACP returns Markdown without the API worker's structured outcome.
		if verdict, ok := markdownVerdict(stdout); ok {
			details["outcome"] = verdict
		}
	}
	if len(notes) > 0 {
		details["notes"] = notes
	}
	if result.Truncated {
		details["truncated"] = true
	}
	suffix := ""
	if reviewStop {
		suffix += "\n\n" + ReviewLoopStopText
	}
	if stage != "" && code == 0 && !result.Killed && stdout != "" {
		return w.saveStagedResult(host, store, saveStagedOpts{
			runID:      runID,
			stage:      stage,
			workerRole: workerRole,
			managed:    managed,
			run:        run,
			cwd:        cwd,
			stdout:     stdout,
			modelID:    modelID,
			details:    details,
			suffix:     suffix,
		})
	}

	var text string
	switch {
	case result.Killed:
		if ctx.Err() != nil {
			text = fmt.Sprintf(CancelledFmt, workerName)
		} else {
			text = fmt.Sprintf(TimedOutFmt, workerName)
		}
	case code != 0:
		diagnostic := firstNonEmpty(stderr, stdout)
		if stage != "" {
			diagnostic = stderr
		}
		if diagnostic == "" {
			diagnostic = fmt.Sprintf(ExitedWithCodeFmt, workerName, code)
		}
		text = diagnostic
	default:
		text = stdout
		if text == "" {
			text = fmt.Sprintf(NoFindingsFmt, workerName)
		}
		if committedOnly {
			text = ScopeCommittedOnly + text
		}
	}

	text += fmt.Sprintf(ActivityLogFmt, feed.Path())
	text += suffix
	return adapter.ToolResult{
		Text:    text,
		Details: details,
		IsError: code != 0 || result.Killed || (stage != "" && stdout == ""),
	}, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

type saveStagedOpts struct {
	runID      string
	stage      string
	workerRole spec.Role
	managed    bool
	run        string
	cwd        string
	stdout     string
	modelID    string
	details    map[string]any
	suffix     string
}

func (w *DiscoverWorker) recordReview(ctx context.Context, runID, report, diff string) bool {
	if runID == "" {
		return false
	}
	tree := progress.Key(diff)
	if w.treeKey != nil {
		tree = w.treeKey(ctx, runID, diff)
	}
	stop := false
	_, err := w.deps.Store.UpdateState(runID, func(s *workflow.State) {
		if !addTrail(s, "review", progress.Key("report", progress.Normalize(report))) {
			stop = true
		}
		if !addTrail(s, "review", progress.Key("tree", tree)) {
			stop = true
		}
	})
	return err == nil && stop
}

func (w *DiscoverWorker) saveStagedResult(host spec.Host, store workflow.Store, opts saveStagedOpts) (adapter.ToolResult, error) {
	run := opts.run
	if run == "" {
		_, root, err := store.CreateRun(workflow.CreateRunOpts{Cwd: opts.cwd})
		if err != nil {
			return adapter.ToolResult{}, err
		}
		run = root
	}
	folder := StageFolderReview
	name := string(spec.Reviewer.Spec().Stage)
	if opts.workerRole == spec.Scout {
		folder = StageFolderDiscover
		name = findingsName
	}
	if opts.managed {
		if opts.workerRole == spec.Scout {
			folder = workflow.Stages[workflow.StageResearch].Folder
			name = spec.Scout.String()
		} else {
			folder = workflow.Stages[workflow.StageExecute].Folder
		}
	}
	artifact, err := WriteWorkerArtifact(store, filepath.Join(run, folder, "output"), name, opts.stdout+"\n")
	if err != nil {
		return adapter.ToolResult{}, err
	}
	if opts.managed && opts.runID != "" {
		host.AppendEntry(workflow.WorkerReceiptType, map[string]any{
			"runId":    opts.runID,
			"stage":    opts.stage,
			"artifact": artifact,
			"model":    opts.modelID,
		})
	}
	return adapter.ToolResult{
		Text:    fmt.Sprintf(StageCompleteFmt, opts.stage, filepath.Base(run), artifact) + "\n\n" + strings.TrimSpace(opts.stdout) + opts.suffix,
		Details: opts.details,
	}, nil
}

var (
	sourcePathRe = regexp.MustCompile(`^[\w./+@ -]+$`)
	citationRe   = regexp.MustCompile(`([\w./+@-]+\.[\w]+):(\d+)(?:-(\d+))?`)
	hunkStartRe  = regexp.MustCompile(` \+(\d+)(?:,\d+)? @@`)
	evidenceRe   = regexp.MustCompile(`(?m)^([^:\n]+:\d+):`)
	spanRe       = regexp.MustCompile(`^([\w./+@-]+\.\w+):(\d+)-(\d+) `)
	outlineRe    = regexp.MustCompile(`^([\w./+@-]+\.\w+)$`)
	outlineRowRe = regexp.MustCompile(`^\s+L(\d+)-(\d+) `)
	bodyRowRe    = regexp.MustCompile(`^(\d+)\t`)
)

func SourcePath(path string) bool {
	if !sourcePathRe.MatchString(path) {
		return false
	}
	parts := strings.Split(path, "/")
	for _, part := range parts {
		if part == "" || fspath.SkipPathPart(part) {
			return false
		}
	}
	return codegraph.IsSourceFile(parts[len(parts)-1])
}

func VerifyCitations(text string, evidence map[string]bool) string {
	return citationRe.ReplaceAllStringFunc(text, func(citation string) string {
		groups := citationRe.FindStringSubmatch(citation)
		path, start, end := groups[1], groups[2], groups[3]
		if !evidence[path+":"+start] {
			return path + " (line unverified)"
		}
		if end != "" && !evidence[path+":"+end] {
			return path + ":" + start
		}
		return citation
	})
}

func DiffCitations(diff string) map[string]bool {
	evidence := map[string]bool{}
	path := ""
	number := 0
	for line := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			path = ""
			number = 0
		case number == 0 && strings.HasPrefix(line, "+++ b/"):
			path = strings.TrimRight(line[6:], whitespaceChars)
		case strings.HasPrefix(line, "@@ "):
			number = hunkStart(line)
		case path != "" && number > 0 && (strings.HasPrefix(line, "+") || strings.HasPrefix(line, " ")):
			evidence[fmt.Sprintf("%s:%d", path, number)] = true
			number++
		}
	}
	return evidence
}

const whitespaceChars = " \t\n\v\f\r\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff"

func hunkStart(line string) int {
	groups := hunkStartRe.FindStringSubmatch(line)
	if groups == nil {
		return 0
	}
	n, err := strconv.Atoi(groups[1])
	if err != nil {
		return 0
	}
	return n
}

const (
	scoutPathLimit      = 80
	scoutFileMatchLimit = 8
	scoutMatchLimit     = 40
	scoutMatchRunes     = 525
)

var (
	errScoutLimit       = errors.New("scout result limit reached")
	ErrScoutScope       = errors.New("Use a working-tree-relative source scope.")
	ErrScoutReadPath    = errors.New("Only working-tree-relative source paths are allowed.")
	ErrScoutReadFile    = errors.New("That file is not readable source.")
	ErrScoutReadMissing = errors.New("That file does not exist.")
)

// scoutScope validates a scout search scope. The scope is always a project
// relative slash path, so anything absolute is rejected, whatever form it takes
// on the host: a leading slash, a drive letter, or a UNC share.
func scoutScope(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	if strings.HasPrefix(path, "/") || strings.HasPrefix(path, `\`) ||
		filepath.IsAbs(path) || filepath.VolumeName(path) != "" || filepath.IsAbs(filepath.FromSlash(path)) {
		return "", ErrScoutScope
	}
	path = filepath.ToSlash(path)
	if path == "." || path == "./" {
		return "", nil
	}
	path = strings.TrimSuffix(strings.TrimPrefix(path, "./"), "/")
	for part := range strings.SplitSeq(path, "/") {
		if part == "" || part == "." || part == ".." || fspath.SkipPathPart(part) {
			return "", ErrScoutScope
		}
	}
	clean := filepath.ToSlash(filepath.Clean(path))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", ErrScoutScope
	}
	return clean, nil
}

func ScoutFiles(ctx context.Context, cwd, query string) (string, error) {
	return scoutPaths(ctx, cwd, "", func(rel string) string {
		if strings.Contains(rel, query) {
			return rel
		}
		return ""
	})
}

func scoutPaths(ctx context.Context, cwd, path string, match func(string) string) (string, error) {
	root, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	scope, err := scoutScope(path)
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	var paths []string
	walkErr := walkSourceScope(ctx, root, scope, func(rel string) error {
		if scope != "" {
			rel = strings.TrimPrefix(rel, scope+"/")
		}
		rel = match(rel)
		if rel == "" || seen[rel] {
			return nil
		}
		seen[rel] = true
		paths = append(paths, rel)
		if len(paths) >= scoutPathLimit {
			return errScoutLimit
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, errScoutLimit) {
		return "", walkErr
	}
	joined := strings.Join(paths, "\n")
	if joined == "" {
		return NoMatchingPaths, nil
	}
	return joined, nil
}

func ScoutSearch(ctx context.Context, cwd, query, path string) (string, error) {
	return scoutSearch(ctx, cwd, query, path, scoutInputs{})
}

func scoutSearch(ctx context.Context, cwd, query, path string, inputs scoutInputs) (string, error) {
	if text, ok := inputs.files[path]; ok {
		matches, more := appendScoutMatches(nil, path, []byte(text), query, scoutMatchLimit)
		if more {
			matches = append(matches, ScoutMoreMatches)
		}
		return scoutMatchText(matches), nil
	}
	scope, err := scoutScope(path)
	if err != nil {
		return "", err
	}
	root, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	var matches []string
	walkErr := walkSourceScope(ctx, root, scope, func(rel string) error {
		data, readErr := readSource(root, rel)
		if readErr != nil {
			return nil
		}
		matches, _ = appendScoutMatches(matches, rel, data, query, scoutFileMatchLimit)
		if len(matches) >= scoutMatchLimit {
			return errScoutLimit
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, errScoutLimit) {
		return "", walkErr
	}
	if errors.Is(walkErr, errScoutLimit) {
		matches = append(matches, ScoutMoreMatches)
	}
	return scoutMatchText(matches), nil
}

func scoutMatchText(matches []string) string {
	content := strings.Join(matches, "\n")
	if content == "" {
		return NoMatchingLines
	}
	return content
}

func appendScoutMatches(matches []string, rel string, data []byte, query string, fileLimit int) ([]string, bool) {
	found := 0
	lineNo := 0
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		lineNo++
		if !bytes.Contains(line, []byte(query)) {
			continue
		}
		if found >= fileLimit || len(matches) >= scoutMatchLimit {
			return matches, true
		}
		matches = append(matches, sliceRunes(fmt.Sprintf("%s:%d: %s", rel, lineNo, line), 0, scoutMatchRunes))
		found++
	}
	return matches, false
}

func ScoutRead(ctx context.Context, cwd, path string, line, limit int) (string, error) {
	return scoutRead(cwd, path, line, limit, scoutInputs{})
}

// scoutInputs are what a review may read besides source: the files it was
// handed, and the changed files of its diff whatever their kind.
type scoutInputs struct {
	files   map[string]string
	changed map[string]bool
	seen    *discovery.Cache
}

func (in scoutInputs) allows(path string) bool {
	return SourcePath(path) || in.changed[path]
}

func scoutRead(cwd, path string, line, limit int, inputs scoutInputs) (string, error) {
	if text, ok := inputs.files[path]; ok {
		return scoutLines(path, []byte(text), line, limit), nil
	}
	if !inputs.allows(path) {
		return "", ErrScoutReadPath
	}
	root, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	if !inputs.changed[path] && ignore.New(root).Ignored(path, false) {
		return "", ErrScoutReadPath
	}
	data, err := readSource(root, path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", ErrScoutReadMissing
		}
		return "", ErrScoutReadFile
	}
	return scoutLines(path, data, line, limit), nil
}

func scoutGitAllow(cwd string, inputs scoutInputs) func(string) bool {
	root, err := filepath.Abs(cwd)
	if err != nil {
		root = cwd
	}
	ignored := ignore.New(root)
	var mu sync.Mutex
	return func(path string) bool {
		if !inputs.allows(path) {
			return false
		}
		if inputs.changed[path] {
			return true
		}
		mu.Lock()
		defer mu.Unlock()
		return !ignored.Ignored(path, false)
	}
}

func scoutLines(path string, data []byte, line, limit int) string {
	if line <= 0 {
		line = 1
	}
	if limit <= 0 {
		limit = 60
	}
	var out []byte
	lineNo, shown := 0, 0
	for text := range bytes.SplitSeq(data, []byte{'\n'}) {
		lineNo++
		if lineNo < line {
			continue
		}
		before := len(out)
		if shown > 0 {
			out = append(out, '\n')
		}
		out = append(out, path...)
		out = append(out, ':')
		out = strconv.AppendInt(out, int64(lineNo), 10)
		out = append(out, ':', ' ')
		if shown > 0 && len(out)+len(text)+1 > scoutOutputBytes {
			out = fmt.Appendf(out[:before], "\n"+ScoutReadMoreFmt, lineNo)
			break
		}
		out = append(out, text...)
		shown++
		if shown == limit {
			break
		}
	}
	if shown == 0 {
		return NoLinesInRange
	}
	return string(out)
}

const (
	scoutTimeout    = 10 * time.Minute
	scoutFilesTool  = toolloop.GlobFilesToolName
	scoutSearchTool = toolloop.GrepSearchToolName
	scoutReadTool   = toolloop.ReadFileToolName
)

var scoutBuiltins = []string{}

type ScoutParams struct {
	Client      *llm.Client
	Model       spec.ModelRef
	Task        string
	Cwd         string
	Diff        string
	Review      bool
	Feed        *worker.Feed
	Mount       *toolloop.Mount
	MaxTurn     int
	reviewFiles map[string]string
	discovery   *discovery.Cache
}

func RunScout(ctx context.Context, runner adapter.Runner, cfg WorkerConfig, params ScoutParams) (res adapter.Result, out *spec.StageOutput, err error) {
	cwd := discoveryRoot(ctx, runner, params.Cwd)
	stage, systemPrompt := spec.StageDiscover, ScoutSystemPrompt
	role := spec.Scout
	if params.Review {
		stage, systemPrompt = spec.StageReview, ReviewerSystemPrompt
		role = spec.Reviewer
	}
	ctx, span := otelmetrics.StartStageSpan(ctx, cfg.TracerProvider, "", string(stage), role.String())
	var spanErr error
	defer func() {
		if spanErr == nil {
			spanErr = err
		}
		otelmetrics.EndSpan(span, spanErr)
	}()
	if _, ok := spec.LookupSchema(stage); !ok {
		return adapter.Result{}, nil, fmt.Errorf("%w: %s", toolloop.ErrUnknownStage, stage)
	}
	evidence := map[string]bool{}
	if params.Diff != "" {
		maps.Copy(evidence, DiffCitations(params.Diff))
	}
	// A scout reads curated repository memory but never writes it.
	inputs := scoutInputs{seen: params.discovery}
	if params.Review {
		inputs.files = params.reviewFiles
		inputs.changed = map[string]bool{}
		for _, file := range diffFiles(params.Diff) {
			inputs.changed[file] = true
		}
	}
	tools := scoutTools(cwd, evidence, cfg.Env, inputs)
	if cfg.Memory != nil {
		tools = append(tools, memorytool.WorkerTools(cfg.Memory, cwd)...)
	}
	loop := &toolloop.Loop{
		Client:       params.Client,
		Model:        params.Model,
		Stage:        stage,
		SystemPrompt: systemPrompt.Text(),
		Prompt:       params.Task,
		Workspace:    cwd,
		Mount:        params.Mount,
		Tools:        tools,
		Builtins:     scoutBuiltins,
		Env:          cfg.Env,
		MaxTurns:     params.MaxTurn,
		Deadline:     scoutTimeout,
		Metrics:      cfg.Metrics,
	}
	output, err := worker.RunLoop(ctx, cfg.AgentLoop, params.Feed, loop)
	if err != nil {
		spanErr = err
		result := adapter.Result{Code: 1, Stderr: err.Error()}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			result.Killed = true
			result.Stderr = ""
			result.Code = 0
		}
		if errors.Is(err, toolloop.ErrMaxTurns) {
			result.Stderr = MaxTurnsAdvice
		}
		return result, nil, nil
	}
	text, err := output.ReportText()
	if err != nil {
		return adapter.Result{}, nil, err
	}
	output.Markdown = VerifyCitations(text, evidence)
	return adapter.Result{Stdout: output.Markdown}, &output, nil
}

func scoutTools(cwd string, evidence map[string]bool, env []string, inputs scoutInputs) []toolloop.Tool {
	var citing sync.Mutex
	cite := func(text string) {
		citing.Lock()
		defer citing.Unlock()
		collectEvidence(text, evidence)
	}
	searchDesc := ScoutSearchDesc
	if len(inputs.files) > 0 {
		searchDesc = ReviewerSearchDesc
	}
	tools := []toolloop.Tool{
		{Name: toolloop.ListToolName, Parallel: true, Description: scoutListDescription.Text(), Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"path":{"type":"string"}}}`), Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var parsed struct {
				Path string `json:"path"`
			}
			if err := toolloop.DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			return scoutPaths(ctx, cwd, parsed.Path, func(rel string) string {
				if name, _, ok := strings.Cut(rel, "/"); ok {
					return name + "/"
				}
				return rel
			})
		}},
		{Name: scoutFilesTool, Parallel: true, Description: ScoutFilesDesc.Text(), Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["pattern"],"properties":{"pattern":{"type":"string"},"path":{"type":"string"}}}`), Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var parsed struct {
				Pattern string `json:"pattern"`
				Path    string `json:"path"`
			}
			if err := toolloop.DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			return scoutPaths(ctx, cwd, parsed.Path, func(rel string) string {
				if ignore.Match(parsed.Pattern, rel) {
					return rel
				}
				return ""
			})
		}},
		{
			Name:        scoutSearchTool,
			Parallel:    true,
			Description: searchDesc.Text(),
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["pattern"],"properties":{"pattern":{"type":"string"},"path":{"type":"string"}}}`),
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var parsed struct {
					Pattern string `json:"pattern"`
					Path    string `json:"path"`
				}
				if err := toolloop.DecodeArgs(args, &parsed); err != nil {
					return "", err
				}
				search := func() (string, error) { return scoutSearch(ctx, cwd, parsed.Pattern, parsed.Path, inputs) }
				var text string
				var err error
				if _, supplied := inputs.files[parsed.Path]; supplied {
					text, err = search()
				} else {
					text, err = inputs.seen.Do(ctx, cwd, scoutSearchTool, args, search)
				}
				cite(text)
				return text, err
			},
		},
	}
	tools = append(tools, toolloop.GitInspectTool(cwd, env, scoutGitAllow(cwd, inputs)))
	// A line the code tools show is as confirmed as one read_file shows.
	for _, tool := range codegraphtools.LoopTools(cwd, env) {
		run := inputs.seen.Tool(cwd, tool).Run
		tool.Run = func(ctx context.Context, args json.RawMessage) (string, error) {
			text, err := run(ctx, args)
			citing.Lock()
			collectSpanEvidence(text, evidence)
			citing.Unlock()
			return text, err
		}
		tools = append(tools, tool)
	}
	reader := toolloop.InputReader(inputs.files, func(path string, line, limit int) (string, error) {
		text, err := scoutRead(cwd, path, line, limit, inputs)
		cite(text)
		return text, err
	})
	if len(inputs.files) == 0 {
		reader.Description = ScoutReadDesc.Text()
	}
	return append(tools, reader)
}

// collectSpanEvidence notes the first and last line of each symbol the code
// tools show: `path:start-end kind name`, or a `path` outline of `Lstart-end`
// rows.
func collectSpanEvidence(text string, evidence map[string]bool) {
	outline, span := "", ""
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\r\n")
		if groups := spanRe.FindStringSubmatch(line); groups != nil {
			evidence[groups[1]+":"+groups[2]] = true
			evidence[groups[1]+":"+groups[3]] = true
			span, outline = groups[1], ""
			continue
		}
		if groups := outlineRe.FindStringSubmatch(line); groups != nil {
			outline, span = groups[1], ""
			continue
		}
		if groups := outlineRowRe.FindStringSubmatch(line); groups != nil && outline != "" {
			evidence[outline+":"+groups[1]] = true
			evidence[outline+":"+groups[2]] = true
			continue
		}
		if groups := bodyRowRe.FindStringSubmatch(line); groups != nil && span != "" {
			evidence[span+":"+groups[1]] = true
		}
	}
}

func collectEvidence(text string, evidence map[string]bool) {
	for _, groups := range evidenceRe.FindAllStringSubmatch(text, -1) {
		evidence[groups[1]] = true
	}
}

var (
	citationFileRe = regexp.MustCompile(`([\w./-]+\.(?:[a-z][a-z0-9]{0,5})):(\d+)(?:-\d+)?`)
	citationSymRe  = regexp.MustCompile(`\b[A-Za-z_]\w*\.[A-Z]\w*`)
)

func (e *Engine) verifyCitations(ctx context.Context, marker spec.Marker, markdown string) {
	files := citationFileRe.FindAllStringSubmatch(markdown, -1)
	symbols := citationSymRe.FindAllString(markdown, -1)
	if len(files) == 0 && len(symbols) == 0 {
		return
	}
	cwd, err := e.runCwd(marker.ID)
	if err != nil || strings.TrimSpace(cwd) == "" {
		return
	}
	cwd = strings.TrimSpace(cwd)
	unverified := make([]string, 0, 4)
	seen := map[string]bool{}
	add := func(text string) {
		if seen[text] || len(unverified) >= 8 {
			return
		}
		seen[text] = true
		unverified = append(unverified, text)
	}
	for _, match := range files {
		citation := match[0]
		path := match[1]
		line, err := strconv.Atoi(match[2])
		if err != nil {
			continue
		}
		if !citationPathSafe(path) {
			continue
		}
		if !citationFileHasLine(cwd, path, line) {
			add(citation)
		}
	}
	if len(symbols) > 0 {
		graph, err := codegraph.Build(ctx, cwd, e.codeGraphOptions())
		if err == nil {
			for _, symbol := range symbols {
				qual, name, ok := strings.Cut(symbol, ".")
				if !ok || !graph.HasQualifier(qual) {
					continue
				}
				if !graph.HasQualified(qual, name) {
					add(symbol)
				}
			}
		}
	}
	if len(unverified) == 0 {
		return
	}
	e.emit(EventEvidence, EvidenceReportData{Stage: stageName(marker.Stage), Unverified: unverified})
}

func citationPathSafe(path string) bool {
	if path == "" || strings.Contains(path, "://") {
		return false
	}
	clean := filepath.Clean(path)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return false
	}
	return true
}

func citationFileHasLine(cwd, path string, line int) bool {
	data, err := os.ReadFile(filepath.Join(cwd, filepath.FromSlash(path)))
	if err != nil {
		return false
	}
	lines := bytes.Count(data, []byte("\n"))
	if len(data) > 0 && data[len(data)-1] != '\n' {
		lines++
	}
	return line >= 1 && line <= lines
}

func feedSummary(err error, result adapter.Result) string {
	if err != nil {
		return worker.Failure(err.Error())
	}
	if result.Killed {
		return worker.Killed
	}
	if result.Code != 0 {
		return worker.Failure(result.Stderr)
	}
	return worker.Done
}

func sliceRunes(text string, start, end int) string {
	runes := []rune(text)
	if start >= len(runes) {
		return ""
	}
	if end > len(runes) {
		end = len(runes)
	}
	if start >= end {
		return ""
	}
	return string(runes[start:end])
}
