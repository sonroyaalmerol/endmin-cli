package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/availability"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/inventory"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/llm"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/modelconfig"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/pipeline"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/router"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/skills"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/workflow"
)

const (
	reviewTimeout   = 175 * time.Second
	reviewMaxBuffer = 8 * 1024 * 1024
	handoffReserve  = 64
	diagnosticBytes = 1024
	artifactReserve = HandoffLimit - handoffReserve
	unmanagedNote   = "02_implement"
	findingsName    = "findings"
	scoutName       = "scout"
)

type Config struct {
	Models modelconfig.Config
}

type Deps struct {
	Host       ports.Host
	Runner     Runner
	Agy        *availability.AgyCatalog
	Doer       availability.Doer
	Endpoints  availability.Endpoints
	Store      workflow.Store
	Config     Config
	Widgets    *Widgets
	Escalator  *router.Escalator
	Classifier *router.Classifier
	LLM        *llm.Client
	Loop       *ReviewLoop
}

type ToolResult struct {
	Text    string
	Details map[string]any
	IsError bool
}

type AgyParams struct {
	Prompt      string   `json:"prompt"`
	Model       string   `json:"model,omitempty"`
	Stage       string   `json:"stage,omitempty"`
	RunID       string   `json:"runId,omitempty"`
	ReviewPaths []string `json:"reviewPaths,omitempty"`
}

type AgyWorker struct {
	deps     Deps
	mu       sync.Mutex
	awaiting map[availability.Role]bool
}

func NewAgyWorker(deps Deps) *AgyWorker {
	return &AgyWorker{deps: deps.withDefaults(), awaiting: map[availability.Role]bool{}}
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

func (d Deps) client() *llm.Client {
	if d.LLM != nil {
		return d.LLM
	}
	return llm.NewClient(d.Config.Models, llm.KeyResolver{Providers: d.Config.Models.Providers, AgentDir: d.Store.AgentDir}, d.Doer)
}

func NewAgyCatalog(runner Runner) *availability.AgyCatalog {
	return availability.NewAgyCatalog(CommandRunner(runner))
}

const commandMaxBuffer = 1 << 20

func CommandRunner(runner Runner) availability.CommandRunner {
	if runner == nil {
		return nil
	}
	return availability.CommandFunc(func(ctx context.Context, name string, args []string) (availability.CommandOutput, error) {
		result, err := runner.Run(ctx, name, args, RunOpts{Timeout: availability.AgyModelsTimeout, MaxBuffer: commandMaxBuffer}, nil)
		if err != nil {
			return availability.CommandOutput{}, err
		}
		if result.Killed {
			return availability.CommandOutput{}, fmt.Errorf("%s %s: timed out", name, strings.Join(args, " "))
		}
		return availability.CommandOutput{Stdout: result.Stdout, Stderr: result.Stderr, Code: result.Code}, nil
	})
}

func (d Deps) inventory(ctx context.Context) inventory.Set {
	workerModels, workerErr := WorkerModels(ctx, d.Config.Models, d.Store.AgentDir)
	agy, agyErr := d.Agy.Models(ctx)
	workerModels = slices.DeleteFunc(workerModels, func(model ports.Model) bool {
		return d.Config.Models.Excluded(model.Provider)
	})
	if d.Config.Models.Excluded(modelconfig.DriverProvider) {
		agy = nil
	}
	return inventory.NewSet(workerModels, workerErr, agy, agyErr)
}

func (w *AgyWorker) ClearAwaiting() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.awaiting = map[availability.Role]bool{}
}

func (w *AgyWorker) isAwaiting(role availability.Role) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.awaiting[role]
}

func (w *AgyWorker) addAwaiting(role availability.Role) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.awaiting[role] = true
}

func (w *AgyWorker) geminiReading(ctx context.Context) (availability.Reading, error) {
	return GeminiReading(ctx, w.deps.Runner)
}

const (
	RoleResearch    = "research"
	RoleReview      = "review"
	RoleImplementer = "implementer"
)

func (w *AgyWorker) chain(inv inventory.Set, cfg modelconfig.Config, discovery bool, requested string) (chain []string, notes []string, missing *inventory.Missing) {
	workerInventory := inventory.Set{Worker: inv.Worker, WorkerErr: inv.WorkerErr}
	agyInventory := inventory.Set{Agy: inv.Agy, AgyErr: inv.AgyErr}
	providers := cfg.RouterConfig().QuotaProviders
	if discovery {
		keys, missing := inv.WorkerCandidates(RoleResearch, cfg.Scouts)
		notes = workerInventory.ChainNotes(RoleResearch, cfg.Scouts, keys, providers, false)
		if requested != "" {
			return lead(requested, keys), append(notes, noteIf(missing)...), nil
		}
		return keys, notes, missing
	}
	agy, agyMissing := inv.AgyCandidates(RoleReview, cfg.Antigravity)
	reviewers, reviewerMissing := inv.WorkerCandidates(RoleReview, cfg.Reviewer)
	chain = append(agy, reviewers...)
	notes = append(agyInventory.ChainNotes(RoleReview, cfg.Antigravity, agy, providers, true), workerInventory.ChainNotes(RoleReview, cfg.Reviewer, reviewers, providers, false)...)
	notes = append(notes, noteIf(agyMissing)...)
	notes = append(notes, noteIf(reviewerMissing)...)
	if requested != "" {
		return lead(requested, chain), notes, nil
	}
	if agyMissing != nil && reviewerMissing != nil {
		return nil, notes, inventory.Neither(RoleReview, agyMissing, reviewerMissing)
	}
	return chain, notes, nil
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

func noteIf(missing *inventory.Missing) []string {
	if missing == nil {
		return nil
	}
	return []string{missing.Error()}
}

func (w *AgyWorker) candidates(chain []string, skipProbe bool, meter *availability.Meter) []availability.Candidate {
	var workerKeys []string
	for _, key := range chain {
		if !modelconfig.IsAntigravity(key) {
			workerKeys = append(workerKeys, key)
		}
	}
	byKey := make(map[string]availability.Candidate, len(workerKeys))
	for _, candidate := range meter.Candidates(workerKeys) {
		byKey[candidate.Key] = candidate
	}
	gemini := meter.Antigravity()
	out := make([]availability.Candidate, 0, len(chain))
	for _, key := range chain {
		if modelconfig.IsAntigravity(key) {
			out = append(out, availability.Candidate{Key: key, Availability: gemini})
			continue
		}
		candidate := byKey[key]
		if !skipProbe {
			candidate.Availability = w.committedFirst(candidate.Availability)
		}
		out = append(out, candidate)
	}
	return out
}

func (w *AgyWorker) committedFirst(next func(ctx context.Context) (availability.Availability, error)) func(ctx context.Context) (availability.Availability, error) {
	return func(ctx context.Context) (availability.Availability, error) {
		git, err := w.exec(ctx, "git", []string{"rev-parse", "--verify", "HEAD"}, RunOpts{Cwd: w.deps.Host.Cwd(), Timeout: committedProbeTime, MaxBuffer: 4096})
		if err != nil {
			return availability.Availability{}, err
		}
		if git.Code != 0 {
			return availability.Availability{Status: availability.StatusUnavailable, Detail: DetailNoCommittedSrc}, nil
		}
		return next(ctx)
	}
}

func (w *AgyWorker) BrowseLogs(ctx context.Context) error {
	return BrowseLogs(ctx, w.deps.Host, w.deps.Store.AgentDir)
}

func errText(text string) error {
	return errors.New(text)
}

func GeminiReading(ctx context.Context, runner Runner) (availability.Reading, error) {
	if runner == nil {
		return availability.GeminiReading(ctx, nil)
	}
	command := availability.CommandFunc(func(ctx context.Context, name string, args []string) (availability.CommandOutput, error) {
		result, err := runner.Run(ctx, name, args, RunOpts{Timeout: availability.GeminiQuotaTimeout, MaxBuffer: 32 * 1024}, nil)
		if err != nil {
			return availability.CommandOutput{}, err
		}
		return availability.CommandOutput{Stdout: result.Stdout, Code: result.Code}, nil
	})
	return availability.GeminiReading(ctx, command)
}

func GeminiQuota(ctx context.Context, runner Runner) (availability.Availability, error) {
	r, err := GeminiReading(ctx, runner)
	return r.Availability, err
}

func (w *AgyWorker) exec(ctx context.Context, name string, args []string, opts RunOpts) (Result, error) {
	return w.deps.Runner.Run(ctx, name, args, opts, nil)
}

func (w *AgyWorker) Execute(ctx context.Context, params AgyParams, onUpdate Update) (ToolResult, error) {
	host := w.deps.Host
	store := w.deps.Store
	cwd := host.Cwd()
	stage := params.Stage
	runID := params.RunID
	reviewPaths := params.ReviewPaths

	if (stage == StageReview && runID == "") || (runID != "" && (stage == "" || !workflow.ValidRunID(runID))) {
		return ToolResult{}, errText(ErrAgyRunID)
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
	discovery := stage == StageDiscover || stage == "" && (requested != "" && research || requested == "" && len(reviewPaths) == 0)
	if stage != "" && requested != "" && discovery != research {
		return ToolResult{}, errText(AgyModelChoiceText(cfg))
	}
	role := availability.RoleReview
	if discovery {
		role = availability.RoleResearch
	}
	if w.isAwaiting(role) {
		return ToolResult{}, errText(ErrWaitForUser)
	}

	chain, notes, missing := w.chain(inv, cfg, discovery, requested)
	if missing != nil {
		return ToolResult{}, errText(missing.Error())
	}
	if requested == "" {
		var byReason map[string][]string
		chain, byReason = cfg.RouterConfig().Ineligible(chain)
		notes = append(notes, modelconfig.IneligibleNotes(byReason)...)
	}
	original := ""
	if len(chain) > 0 {
		original = chain[0]
	}
	meter := availability.NewMeter(host, w.deps.Doer, w.deps.Endpoints, w.geminiReading)
	candidates := w.candidates(chain, discovery || stage != "", meter)

	var routed routeTask
	var routerNotes []string
	if requested == "" && (discovery && w.deps.routingEnabled() || !discovery && w.deps.reviewRoutingEnabled()) {
		routerStage := RouterStageReview
		if discovery {
			routerStage = RouterStageDiscover
		}
		var err error
		routed, candidates, original, routerNotes, err = w.routeDispatch(ctx, params, routerStage, original, candidates, meter)
		if err != nil {
			return ToolResult{}, err
		}
	}

	selected, err := availability.ResolveModel(ctx, host, role, original, candidates, false)
	if err != nil {
		return ToolResult{}, err
	}
	if selected == "" {
		w.addAwaiting(role)
		return ToolResult{}, errText(fmt.Sprintf(ErrNoRoleModelFmt, role))
	}
	if routed.key != "" {
		routed.record(w.deps, selected)
	}

	useReviewer := !discovery && !modelconfig.IsAntigravity(selected)
	committedOnly := useReviewer && stage == "" && len(reviewPaths) == 0
	skillStage := stage
	if skillStage == "" {
		skillStage = RouterStageReview
		if discovery {
			skillStage = RouterStageDiscover
		}
	}
	skillAccess := skills.AccessRead
	if discovery || useReviewer {
		skillAccess = skills.AccessScoutTool
	}
	skillSel, _ := w.deps.selectSkills(ctx, skillStage, params.Prompt, cwd)
	modelID := modelconfig.AntigravityID(selected)
	workerName := WorkerAntigravity
	switch {
	case discovery:
		workerName = WorkerDiscovery
	case useReviewer:
		workerName = ReviewerWorkerName(selected)
	}

	workspace := store.Workspace()
	run := ""
	if runID != "" {
		run = store.RunDir(runID)
	}
	managed := false
	if run != "" {
		_, err := os.ReadFile(filepath.Join(run, "state.json"))
		switch {
		case err == nil:
			managed = true
		case errors.Is(err, os.ErrNotExist):
		default:
			return ToolResult{}, err
		}
	}

	task := fmt.Sprintf(BaseTaskFmt, params.Prompt)
	if stage != "" {
		contract, err := os.ReadFile(filepath.Join(workspace, "workers", stage+".md"))
		if err != nil {
			return ToolResult{}, err
		}
		task += fmt.Sprintf(StageContractFmt, string(contract))
		if run != "" {
			cwdNote, err := os.ReadFile(filepath.Join(run, "cwd.txt"))
			if err != nil {
				return ToolResult{}, err
			}
			if string(cwdNote) != cwd {
				return ToolResult{}, errText(ErrRunDifferentDir)
			}
			if stage == StageReview {
				note := filepath.Join(run, unmanagedNote, "output", "change.md")
				if managed {
					note = store.ArtifactPath(runID, workflow.StageExecute)
				}
				changeNote, err := ReadChangeNote(note)
				if err != nil {
					return ToolResult{}, err
				}
				task += fmt.Sprintf(ImplementationHandoffFmt, changeNote)
			}
		}
	}
	task += skillText(skillSel, skillAccess)

	diff := ""
	if committedOnly {
		task += CommittedOnlyNote
	} else if stage == StageReview || (!discovery && len(reviewPaths) > 0) {
		diff, err = ReviewDiff(ctx, w.deps.Runner, cwd, reviewPaths)
		if err != nil {
			return ToolResult{}, err
		}
		task += fmt.Sprintf(ScopedDiffReviewFmt, diff)
	}

	workerLabel := LabelReviewer
	if discovery {
		workerLabel = LabelScout
	}
	logPath := StandaloneLogPath(store.AgentDir, time.Now(), discovery)
	if run != "" && managed && stage != "" {
		folder := workflow.Stages[workflow.StageExecute].Folder
		kind := StageReview
		if discovery {
			folder = workflow.Stages[workflow.StageResearch].Folder
			kind = scoutName
		}
		logPath = filepath.Join(run, folder, "output", fmt.Sprintf("%s-%d.log", kind, time.Now().UnixMilli()))
	}
	feed := CreateFeed(host, w.deps.Widgets, workerLabel+" "+modelID, logPath, onUpdate)
	if note := skillNote(skillSel); note != "" {
		feed.Add(note)
	}
	for _, note := range append(slices.Clone(notes), routerNotes...) {
		feed.Add(note)
	}

	var (
		result  Result
		handoff *pipeline.Output
	)
	if discovery || useReviewer {
		ref, refErr := modelRef(selected)
		if refErr != nil {
			return ToolResult{}, refErr
		}
		var scoutOutput *pipeline.Output
		result, scoutOutput, err = RunScout(ctx, w.deps.Runner, w.deps.Config, ScoutParams{
			Client: w.deps.client(),
			Model:  ref,
			Task:   task,
			Cwd:    cwd,
			Diff:   diff,
			Review: !discovery,
			Feed:   feed,
		})
		handoff = scoutOutput
	} else {
		schema, ok := pipeline.Lookup(pipeline.StageReview)
		if !ok {
			return ToolResult{}, errText(ErrAgyNoResult)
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
	feed.Finish(FeedDone)
	if err != nil {
		return ToolResult{}, err
	}

	stdout := strings.TrimSpace(result.Stdout)
	stderr := strings.TrimSpace(result.Stderr)
	code := result.Code
	if handoff != nil {
		stdout = strings.TrimSpace(handoff.Markdown)
		stderr = ""
		code = 0
	}
	reviewStop := false
	if !discovery && stage == StageReview && handoff != nil {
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
	if routed.key != "" {
		details["router"] = routerNotes
		suffix = routerSuffix(routerNotes)
	}
	if stage != "" && code == 0 && !result.Killed && stdout != "" {
		return w.saveStagedResult(host, store, saveStagedOpts{
			runID:     runID,
			stage:     stage,
			discovery: discovery,
			managed:   managed,
			run:       run,
			cwd:       cwd,
			stdout:    stdout,
			modelID:   modelID,
			details:   details,
			suffix:    suffix,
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

	if ctx.Err() == nil && !result.Killed && code != 0 && !availability.TimeoutFailure(text) && availability.AvailabilityFailure(text) {
		w.addAwaiting(role)
		reason := availability.FailureLabel(text)
		replacement, err := availability.ChooseReplacement(ctx, host, role, original, selected, candidates, reason, true)
		if err != nil {
			return ToolResult{}, err
		}
		if replacement != "" {
			text += fmt.Sprintf(SelectedReplacementFmt, replacement)
		} else {
			text += NoReplacementSelected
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

func (w *AgyWorker) routeDispatch(ctx context.Context, params AgyParams, stage, original string, candidates []availability.Candidate, meter *availability.Meter) (routeTask, []availability.Candidate, string, []string, error) {
	rankKeys := candidateKeys(candidates)
	task := w.deps.routeTask(params.RunID, stage, params.Prompt, rankKeys)
	decision := task.decide(ctx, w.deps, meter, params.Prompt, rankKeys)
	notes := task.notes(decision)
	candidates = dropExcluded(candidates, decision.Excluded)
	ordered := router.ApplyOrder(rankKeys, decision, task.exclude)
	if decision.DropUnscored {
		candidates = keepKeys(candidates, ordered)
	}
	if slices.Contains(decision.Excluded, original) || decision.DropUnscored && !slices.Contains(ordered, original) {
		original = ""
		if len(candidates) > 0 {
			original = candidates[0].Key
		}
	}
	candidates = orderCandidates(candidates, ordered)
	ready, notes, err := firstReady(ctx, candidates, notes)
	if err != nil {
		return task, candidates, original, notes, err
	}
	if ready != "" {
		original = ready
	}
	return task, candidates, original, notes, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func agyFinalResult(col *agyCollector, stderr string, code int) (string, string, int) {
	response, isString := col.final["response"].(string)
	if !col.malformed && col.final["status"] == "SUCCESS" && isString && strings.TrimSpace(response) != "" {
		return strings.TrimSpace(response), stderr, code
	}
	if stderr == "" {
		stderr = ErrAgyNoResult
	}
	return "", stderr, 1
}

type saveStagedOpts struct {
	runID     string
	stage     string
	discovery bool
	managed   bool
	run       string
	cwd       string
	stdout    string
	modelID   string
	details   map[string]any
	suffix    string
}

func (w *AgyWorker) saveStagedResult(host ports.Host, store workflow.Store, opts saveStagedOpts) (ToolResult, error) {
	run := opts.run
	if run == "" {
		_, root, err := store.CreateRun(workflow.CreateRunOpts{Cwd: opts.cwd})
		if err != nil {
			return ToolResult{}, err
		}
		run = root
		if err := os.MkdirAll(filepath.Join(run, unmanagedNote, "output"), 0o700); err != nil {
			return ToolResult{}, err
		}
	}
	folder := StageFolderReview
	name := StageReview
	if opts.discovery {
		folder = StageFolderDiscover
		name = findingsName
	}
	if opts.managed {
		if opts.discovery {
			folder = workflow.Stages[workflow.StageResearch].Folder
			name = scoutName
		} else {
			folder = workflow.Stages[workflow.StageExecute].Folder
		}
	}
	bounded := TruncateHead(opts.stdout, artifactReserve)
	content := bounded.Content
	if bounded.Truncated {
		content += HandoffTruncNote
	}
	artifact, err := WriteWorkerArtifact(filepath.Join(run, folder, "output"), name, content+"\n")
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
