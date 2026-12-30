package coding

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/engine"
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
	Pass     bool
	Approved map[string]bool
	Handoff  string
	Diff     string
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
		others := func(role spec.Role) []string {
			return slices.DeleteFunc(slices.Clone(cfg.ChainFor(role, current)), func(key string) bool { return key == current.ModelKey() })
		}
		if chain = others(spec.PassReviewer); len(chain) == 0 {
			chain = others(spec.Reviewer)
		}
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
					for _, path := range store.ReviewInputs(host, runID) {
						if !strings.Contains(changeNote, path) {
							continue
						}
						content, err := store.ReadFile(path)
						if errors.Is(err, os.ErrNotExist) {
							continue
						}
						if err != nil {
							return adapter.ToolResult{}, err
						}
						reviewFiles[path] = string(content)
					}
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
	var approvedFiles map[string]bool
	if params.Verify != nil {
		approvedFiles = params.Verify.Approved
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
				ReviewFiles: reviewFiles,
				Approved:    approvedFiles,
				Discovery:   w.deps.discovery,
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
		Ledger:   w.Ledger(),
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
		if !engine.AddTrail(s, "review", progress.Key("report", progress.Normalize(report))) {
			stop = true
		}
		if !engine.AddTrail(s, "review", progress.Key("tree", tree)) {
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

type ScoutParams = discovery.ScoutParams

var (
	ErrScoutScope       = discovery.ErrScoutScope
	ErrScoutReadPath    = discovery.ErrScoutReadPath
	ErrScoutReadFile    = discovery.ErrScoutReadFile
	ErrScoutReadMissing = discovery.ErrScoutReadMissing
)

func SourcePath(path string) bool { return discovery.SourcePath(path) }

func VerifyCitations(text string, evidence map[string]bool) string {
	return discovery.VerifyCitations(text, evidence)
}

func DiffCitations(diff string) map[string]bool { return discovery.DiffCitations(diff) }

func diffFiles(diff string) []string { return discovery.DiffFiles(diff) }

func ScoutFiles(ctx context.Context, cwd, query string) (string, error) {
	return discovery.ScoutFiles(ctx, cwd, query)
}

func ScoutSearch(ctx context.Context, cwd, query, path string) (string, error) {
	return discovery.ScoutSearch(ctx, cwd, query, path)
}

func ScoutRead(ctx context.Context, cwd, path string, line, limit int) (string, error) {
	return discovery.ScoutRead(ctx, cwd, path, line, limit)
}

func RunScout(ctx context.Context, runner adapter.Runner, cfg WorkerConfig, params ScoutParams) (adapter.Result, *spec.StageOutput, error) {
	return discovery.RunScout(ctx, runner, cfg, params)
}

func (e *Engine) verifyCitations(ctx context.Context, marker spec.Marker, markdown string) {
	cwd, err := e.runCwd(marker.ID)
	if err != nil || strings.TrimSpace(cwd) == "" {
		return
	}
	unverified := discovery.Unverified(ctx, strings.TrimSpace(cwd), markdown, e.codeGraphOptions())
	if len(unverified) == 0 {
		return
	}
	e.Emit(EventEvidence, EvidenceReportData{Stage: stageName(marker.Stage), Unverified: unverified})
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
