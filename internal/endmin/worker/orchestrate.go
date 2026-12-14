package worker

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

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/agycatalog"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/backend"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/skills"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

const (
	reviewTimeout   = 175 * time.Second
	reviewMaxBuffer = 8 * 1024 * 1024
	handoffReserve  = 64
	diagnosticBytes = 1024
	artifactReserve = HandoffLimit - handoffReserve
	unmanagedNote   = "02_implement"
	findingsName    = "findings"
)

var errStageAttempt = errors.New("worker stage attempt failed")

type Config struct {
	Models   modelconfig.Config
	Secrets  llm.SecretSource
	Skills   SkillSource
	Env      []string
	Registry *backend.Registry
}

type Deps struct {
	Host     ports.Host
	Runner   Runner
	Agy      *agycatalog.AgyCatalog
	Doer     llm.Doer
	Store    workflow.Store
	Config   Config
	Widgets  *Widgets
	LLM      *llm.Client
	Loop     *ReviewLoop
	Registry *backend.Registry
}

type ToolResult struct {
	Text    string
	Details map[string]any
	IsError bool
}

type DiscoverParams struct {
	Prompt      string   `json:"prompt"`
	Model       string   `json:"model,omitempty"`
	Stage       string   `json:"stage,omitempty"`
	RunID       string   `json:"runId,omitempty"`
	ReviewPaths []string `json:"reviewPaths,omitempty"`
	Evidence    string   `json:"-"`
}

type DiscoverWorker struct {
	deps     Deps
	mu       sync.Mutex
	awaiting map[role.Role]bool
	ledger   *failover.Ledger
}

func NewDiscoverWorker(deps Deps) *DiscoverWorker {
	return &DiscoverWorker{deps: deps.withDefaults(), awaiting: map[role.Role]bool{}, ledger: failover.NewLedger(nil)}
}

func (w *DiscoverWorker) ClearSkipped() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ledger = failover.NewLedger(nil)
}

func (w *DiscoverWorker) failoverLedger() *failover.Ledger {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ledger
}

func (d Deps) withDefaults() Deps {
	if d.Widgets == nil {
		d.Widgets = DefaultWidgets
	}
	if d.Agy == nil {
		d.Agy = NewAgyCatalog(d.Runner)
	}
	if d.Loop == nil {
		d.Loop = NewReviewLoop()
	}
	return d
}

func (d Deps) mount(runID string) *llm.Mount {
	if d.Store.FS == nil || !workflow.ValidRunID(runID) {
		return nil
	}
	sub, err := fs.Sub(d.Store.FS, "runs/"+runID)
	if err != nil {
		return nil
	}
	return llm.WithMount(d.Store.RunDir(runID), sub)
}

func (d Deps) client() *llm.Client {
	if d.LLM != nil {
		return d.LLM
	}
	return llm.NewClient(d.Config.Models, llm.KeyResolver{Providers: d.Config.Models.Providers, AgentDir: d.Store.AgentDir, Secrets: d.Config.Secrets}, d.Doer)
}

func NewAgyCatalog(runner Runner) *agycatalog.AgyCatalog {
	return agycatalog.NewAgyCatalog(CommandRunner(runner))
}

const commandMaxBuffer = 1 << 20

func CommandRunner(runner Runner) agycatalog.CommandRunner {
	if runner == nil {
		return nil
	}
	return agycatalog.CommandFunc(func(ctx context.Context, name string, args []string) (agycatalog.CommandOutput, error) {
		result, err := runner.Run(ctx, name, args, RunOpts{Timeout: agycatalog.AgyModelsTimeout, MaxBuffer: commandMaxBuffer}, nil)
		if err != nil {
			return agycatalog.CommandOutput{}, err
		}
		if result.Killed {
			return agycatalog.CommandOutput{}, fmt.Errorf("%s %s: timed out", name, strings.Join(args, " "))
		}
		return agycatalog.CommandOutput{Stdout: result.Stdout, Stderr: result.Stderr, Code: result.Code}, nil
	})
}

func (d Deps) registry() *backend.Registry {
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
	return backend.NewRegistry(backend.Deps{
		Config:   d.Config.Models,
		AgentDir: agentDir,
		Secrets:  d.Config.Secrets,
		Doer:     d.Doer,
	})
}

func (d Deps) inventory(ctx context.Context) inventory.Set {
	workerModels, workerErr := WorkerModels(ctx, d.Config.Models, d.Store.AgentDir, d.Config.Secrets)
	var agy []ports.Model
	var agyErr error
	if d.registry().Policy().DisableAntigravity {
		agyErr = agycatalog.ErrAntigravityDisabled
	} else {
		agy, agyErr = d.Agy.Models(ctx)
	}
	workerModels = slices.DeleteFunc(workerModels, func(model ports.Model) bool {
		return d.Config.Models.Excluded(model.Provider)
	})
	if d.registry().Policy().DisableAntigravity || d.Config.Models.Excluded(modelconfig.DriverProvider) {
		agy = nil
	}
	return inventory.NewSet(workerModels, workerErr, agy, agyErr)
}

func (d Deps) runnable(ctx context.Context) failover.Runnable {
	return d.registry().Runnable(ctx)
}

func (w *DiscoverWorker) ClearAwaiting() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.awaiting = map[role.Role]bool{}
}

func (w *DiscoverWorker) isAwaiting(r role.Role) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.awaiting[r]
}

func (w *DiscoverWorker) addAwaiting(r role.Role) {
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
	return BrowseLogs(ctx, w.deps.Host, w.deps.Store.AgentDir)
}

func errText(text string) error {
	return errors.New(text)
}

func (w *DiscoverWorker) Execute(ctx context.Context, params DiscoverParams, onUpdate Update) (ToolResult, error) {
	host := w.deps.Host
	store := w.deps.Store
	cwd := host.Cwd()
	stage := params.Stage
	runID := params.RunID
	reviewPaths := params.ReviewPaths

	if (stage == string(role.Reviewer.Spec().Stage) && runID == "") || (runID != "" && (stage == "" || !workflow.ValidRunID(runID))) {
		return ToolResult{}, errText(ErrDiscoverRunID)
	}
	cfg := w.deps.Config.Models
	inv := w.deps.inventory(ctx)
	requested := ""
	if params.Model != "" {
		model, err := inv.Resolve(params.Model)
		if err != nil {
			return ToolResult{}, err
		}
		requested = model.Key()
	}
	research := researchModel(cfg, requested)
	workerRole := role.Reviewer
	if stage == string(role.Scout.Spec().Stage) || stage == "" && (requested != "" && research || requested == "" && len(reviewPaths) == 0) {
		workerRole = role.Scout
	}
	if stage != "" && requested != "" && (workerRole == role.Scout) != research {
		return ToolResult{}, errText(DiscoverModelChoiceText(cfg))
	}
	if w.isAwaiting(workerRole) {
		return ToolResult{}, errText(ErrWaitForUser)
	}

	chain := cfg.Chain(workerRole)
	if requested != "" {
		chain = lead(requested, chain)
	}

	skillSel, _ := w.deps.selectSkills(params.Prompt, cwd)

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
			return ToolResult{}, err
		}
	}

	base := fmt.Sprintf(BaseTaskFmt, params.Prompt)
	if stage != "" {
		contract, err := store.ReadFile(filepath.Join(workspace, "workers", stage+".md"))
		if err != nil {
			return ToolResult{}, err
		}
		base += fmt.Sprintf(StageContractFmt, string(contract))
		if run != "" {
			cwdNote, err := store.ReadFile(filepath.Join(run, "cwd.txt"))
			if err != nil {
				return ToolResult{}, err
			}
			if string(cwdNote) != cwd {
				return ToolResult{}, errText(ErrRunDifferentDir)
			}
			if stage == string(role.Reviewer.Spec().Stage) {
				note := filepath.Join(run, unmanagedNote, "output", "change.md")
				if managed {
					note = store.ArtifactPath(runID, workflow.StageExecute)
				}
				changeNote, err := ReadChangeNote(store, note)
				if err != nil {
					return ToolResult{}, err
				}
				base += fmt.Sprintf(ImplementationHandoffFmt, changeNote)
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
		feed          *Feed
		result        Result
		handoff       *pipeline.Output
	)
	buildTask := func() (string, error) {
		skillAccess := skills.AccessRead
		if workerRole == role.Scout || useReviewer {
			skillAccess = skills.AccessScoutTool
		}
		built := base + skillText(skillSel, skillAccess)
		if workerRole == role.Reviewer {
			built = AppendReviewEvidence(built, params.Evidence)
		}
		switch {
		case committedOnly:
			built += CommittedOnlyNote
		case stage == string(role.Reviewer.Spec().Stage) || (workerRole == role.Reviewer && len(reviewPaths) > 0):
			if diff == "" {
				var err error
				diff, err = ReviewDiff(ctx, w.deps.Runner, cwd, reviewPaths)
				if err != nil {
					return "", err
				}
			}
			built += fmt.Sprintf(ScopedDiffReviewFmt, diff)
		}
		return built, nil
	}
	try := func(candidate string) error {
		reg := w.deps.registry()
		b, ref, resolveErr := reg.Resolve(candidate)
		selected = candidate
		modelID = modelconfig.AntigravityID(candidate)
		useReviewer = workerRole == role.Reviewer && resolveErr == nil && b.Kind() == backend.KindAPI
		committedOnly = useReviewer && stage == "" && len(reviewPaths) == 0
		workerName = WorkerAntigravity
		switch {
		case workerRole == role.Scout:
			workerName = WorkerDiscovery
		case useReviewer:
			workerName = ReviewerWorkerName(candidate)
		}
		task, err := buildTask()
		if err != nil {
			return err
		}
		workerLabel := LabelReviewer
		if workerRole == role.Scout {
			workerLabel = LabelScout
		}
		feed = CreateFeed(host, w.deps.Widgets, workerLabel+" "+modelID, StandaloneLogPath(store.AgentDir, time.Now(), workerRole), onUpdate)
		if note := skillNote(skillSel); note != "" {
			feed.Add(note)
		}
		for _, note := range notes {
			feed.Add(note)
		}
		handoff = nil
		if workerRole == role.Scout || useReviewer {
			ref, refErr := modelRef(candidate)
			if refErr != nil {
				feed.Finish(feedSummary(refErr, result))
				return refErr
			}
			var scoutOutput *pipeline.Output
			result, scoutOutput, err = RunScout(ctx, w.deps.Runner, w.deps.Config, ScoutParams{
				Client: w.deps.client(),
				Model:  ref,
				Task:   task,
				Cwd:    cwd,
				Diff:   diff,
				Review: workerRole == role.Reviewer,
				Feed:   feed,
				Mount:  w.deps.mount(runID),
			})
			handoff = scoutOutput
		} else {
			disabled := reg.Policy().DisableAntigravity
			if resolveErr != nil {
				feed.Finish(FeedFailed)
				return failover.With(failover.Unavailable, resolveErr)
			}
			if b.Kind() == backend.KindACP {
				workerResult, workerErr := b.ExecuteWorker(ctx, backend.WorkerRequest{
					Model:    ref.ID,
					Prompt:   task,
					RunID:    runID,
					Cwd:      cwd,
					Stdin:    "",
					Timeout:  reviewTimeout,
					ReadOnly: true,
				})
				result = Result{Stdout: workerResult.Stdout, Stderr: workerResult.Stderr, Code: workerResult.Code, Killed: workerResult.Killed, Truncated: workerResult.Truncated}
				err = workerErr
				attemptErr = err
				feed.Finish(feedSummary(err, result))
				if err != nil {
					return err
				}
				if result.Code != 0 && !result.Killed {
					if kind := failover.ClassifyText(firstNonEmpty(strings.TrimSpace(result.Stderr), strings.TrimSpace(result.Stdout))); kind != failover.None {
						return failover.With(kind, errStageAttempt)
					}
				}
				return nil
			}
			if disabled {
				feed.Finish(FeedFailed)
				return failover.With(failover.Unavailable, agycatalog.ErrAntigravityDisabled)
			}
			schema, ok := pipeline.Lookup(pipeline.StageReview)
			if !ok {
				feed.Finish(FeedFailed)
				return failover.With(failover.Unavailable, errText(ErrAgyNoResult))
			}
			args := func(prompt string) []string {
				return []string{
					"--model", modelID,
					"--mode", "plan",
					"--sandbox",
					"--output-format", "stream-json",
					"--print-timeout", "170s",
					"--print", prompt + AgyPromptSuffix,
				}
			}
			var output pipeline.Output
			output, result, err = RunAgyHandoff(ctx, w.deps.Runner, args, task, pipeline.StageReview, schema, RunOpts{Cwd: cwd, Timeout: reviewTimeout, MaxBuffer: reviewMaxBuffer}, JSONLines(NewAgyParser().Parse, feed))
			if err == nil && result.Code == 0 && !result.Killed {
				handoff = &output
			}
		}
		attemptErr = err
		feed.Finish(feedSummary(err, result))
		if err != nil {
			return err
		}
		if result.Code != 0 && !result.Killed && handoff == nil {
			if kind := failover.ClassifyText(firstNonEmpty(strings.TrimSpace(result.Stderr), strings.TrimSpace(result.Stdout))); kind != failover.None {
				return failover.With(kind, errStageAttempt)
			}
		}
		return nil
	}
	walked, walkErr := failover.Walk(ctx, failover.WalkOptions{
		Slot:     string(workerRole),
		List:     chain,
		Runnable: w.deps.runnable(ctx),
		Ledger:   w.failoverLedger(),
		Try:      try,
		OnSkip: func(model, reason string) {
			notes = append(notes, fmt.Sprintf("%s: %s", model, reason))
		},
	})
	if walkErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			if attemptErr != nil {
				return ToolResult{}, attemptErr
			}
			return ToolResult{}, ctxErr
		}
		var exhausted *failover.ExhaustedError
		if !errors.As(walkErr, &exhausted) {
			return ToolResult{}, walkErr
		}
		w.addAwaiting(workerRole)
		details := map[string]any{}
		if len(notes) > 0 {
			details["notes"] = notes
		}
		return ToolResult{
			Text:    fmt.Sprintf(NoRoleModelFmt, workerRole, strings.Join(notes, "; ")),
			Details: details,
			IsError: true,
		}, nil
	}
	selected = walked
	modelID = modelconfig.AntigravityID(selected)

	stdout := strings.TrimSpace(result.Stdout)
	stderr := strings.TrimSpace(result.Stderr)
	code := result.Code
	if handoff != nil {
		stdout = strings.TrimSpace(handoff.Markdown)
		stderr = ""
		code = 0
	}
	reviewStop := false
	if workerRole == role.Reviewer && stage == string(role.Reviewer.Spec().Stage) && handoff != nil {
		reviewStop = w.deps.Loop.Record(runID, handoff.Outcome) > ReviewChangeLimit
	}

	details := map[string]any{"model": modelID, "exitCode": code}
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
			diagnostic = TruncateHead(stderr, diagnosticBytes).Content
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
	return ToolResult{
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
	workerRole role.Role
	managed    bool
	run        string
	cwd        string
	stdout     string
	modelID    string
	details    map[string]any
	suffix     string
}

func (w *DiscoverWorker) saveStagedResult(host ports.Host, store workflow.Store, opts saveStagedOpts) (ToolResult, error) {
	run := opts.run
	if run == "" {
		_, root, err := store.CreateRun(workflow.CreateRunOpts{Cwd: opts.cwd})
		if err != nil {
			return ToolResult{}, err
		}
		run = root
	}
	folder := StageFolderReview
	name := string(role.Reviewer.Spec().Stage)
	if opts.workerRole == role.Scout {
		folder = StageFolderDiscover
		name = findingsName
	}
	if opts.managed {
		if opts.workerRole == role.Scout {
			folder = workflow.Stages[workflow.StageResearch].Folder
			name = role.Scout.String()
		} else {
			folder = workflow.Stages[workflow.StageExecute].Folder
		}
	}
	bounded := TruncateHead(opts.stdout, artifactReserve)
	content := bounded.Content
	if bounded.Truncated {
		content += HandoffTruncNote
	}
	artifact, err := WriteWorkerArtifact(store, filepath.Join(run, folder, "output"), name, content+"\n")
	if err != nil {
		return ToolResult{}, err
	}
	if opts.managed && opts.runID != "" {
		host.AppendEntry(workflow.WorkerReceiptType, map[string]any{
			"runId":    opts.runID,
			"stage":    opts.stage,
			"artifact": artifact,
			"model":    opts.modelID,
		})
	}
	return ToolResult{
		Text:    fmt.Sprintf(StageCompleteFmt, opts.stage, filepath.Base(run), artifact) + opts.suffix,
		Details: opts.details,
	}, nil
}
