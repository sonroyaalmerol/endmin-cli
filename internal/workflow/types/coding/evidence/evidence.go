package evidence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/checks"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

const (
	EventCheckStarted      = "check_started"
	EventCheckFinished     = "check_finished"
	EventEvidence          = "evidence_report"
	ErrNoActiveStage       = "No active workflow stage here. For new work use workflow_start."
	ErrCheckScope          = "scope must be impacted or all."
	ErrProjectChecksDenied = "Project checks from .endmin/checks.json need an approval and none was recorded; run workflow_check in Execute."
	ErrChecksDisabled      = "Evidence checks are disabled by the evidence.enabled config."
	ErrPreExecuteChecks    = "Pre-execute checks are disabled; run workflow_check in Execute."

	ReviewMaxPaths    = 16
	ReviewEvidenceFmt = "\n\n## Evidence\n%s"
	BaselineHeadNote  = "- ran on: a clean checkout of head, without uncommitted or untracked files"
	DeviationsHeading = "Deviations"

	ErrReviewPaths        = "Scoped review needs one to sixteen explicit repository-relative source paths."
	ErrReviewWorktree     = "Scoped review needs a Git worktree."
	ErrReviewUntracked    = "Scoped review cannot include untracked paths. No review was dispatched."
	ErrReviewDiff         = "Scoped review needs a nonempty tracked diff below 48 KiB. Narrow the review scope."
	ErrHandoffNoteSize    = "The implementation handoff is empty."
	ErrEvidenceStale      = "no full workflow_check run matches the current workspace; run workflow_check scope=all"
	ErrEvidencePartial    = "the latest workflow_check scope=all run did not cover every detected check; run workflow_check scope=all"
	ErrEvidenceDeviations = "new failures not addressed in Deviations"
	ErrEvidenceOverride   = "the detected checks could not be read; fix .endmin/checks.json"

	evidenceKindCheck     = workflow.EvidenceCheck
	evidenceKindBaseline  = "baseline"
	evidenceKindMutation  = "mutation"
	mutationSnippetCap    = 512
	evidenceRecordExt     = ".json"
	recordedMark          = "\n\nevidence: "
	reviewMutationCap     = 8
	evidenceDirRel        = workflow.EvidenceDir
	evidenceApprovalName  = "approval.json"
	evidenceJSONCap       = 256 << 10
	evidenceSummaryCap    = 4 << 10
	evidenceReadCap       = 12 << 10
	evidencePruneCap      = 64
	scopeAll              = "all"
	scopeImpacted         = "impacted"
	approvalRunOption     = "Run checks"
	approvalSkipOption    = "Skip checks"
	reviewDiffMaxBuffer   = 48 * 1024
	reviewEvidenceDeclCap = 12
	reviewEvidenceTestCap = 8
	evidenceGateSkip      = "not a Git repository; the evidence gate was skipped"
	evidenceGateNoChecks  = "no checks detected; the evidence gate was skipped"
)

const ViolationEvidence = spec.ViolationCode("evidence")

type CheckStartedData struct {
	Run    string   `json:"run"`
	Stage  string   `json:"stage"`
	Checks []string `json:"checks"`
	Scope  string   `json:"scope"`
}

type CheckFinishedData struct {
	ID       string `json:"id"`
	Baseline bool   `json:"baseline,omitempty"`
	Passed   int    `json:"passed"`
	Failed   int    `json:"failed"`
	New      int    `json:"new"`
	Unknown  int    `json:"unknown"`
	Fixed    int    `json:"fixed"`
	Flaky    int    `json:"flaky"`
}

type EvidenceReportData struct {
	Stage      string   `json:"stage"`
	Unverified []string `json:"unverified,omitempty"`
	Reasons    []string `json:"reasons,omitempty"`
}

type workflowCheckParams struct {
	Checks   []string `json:"checks,omitempty"`
	Scope    string   `json:"scope,omitempty"`
	Coverage *bool    `json:"coverage,omitempty"`
}

type workflowEvidenceParams struct {
	ID string `json:"id,omitempty"`
}

type evidenceRecord struct {
	ID         string                     `json:"id"`
	Kind       string                     `json:"kind"`
	Run        string                     `json:"run"`
	Stage      string                     `json:"stage"`
	Cwd        string                     `json:"cwd,omitempty"`
	Head       string                     `json:"head,omitempty"`
	Tree       string                     `json:"tree,omitempty"`
	Scope      string                     `json:"scope,omitempty"`
	Checks     []string                   `json:"checks,omitempty"`
	Commands   []string                   `json:"commands,omitempty"`
	CommandKey string                     `json:"commandKey,omitempty"`
	Timed      bool                       `json:"truncated,omitempty"`
	Report     *checks.Report             `json:"report,omitempty"`
	Delta      *checks.Delta              `json:"delta,omitempty"`
	Coverage   *checks.DiffCoverageResult `json:"coverage,omitempty"`
	Mutation   *toolloop.MutationResult   `json:"mutation,omitempty"`
}

type Config struct {
	Store            workflow.Store
	AgentDir         string
	Env              []string
	Emit             func(kind string, data any)
	EvidenceConfig   func() spec.EvidenceConfig
	LiveMarker       func() (spec.Marker, bool)
	RunCwd           func(id string) (string, error)
	PendingDiff      func(ctx context.Context, cwd string) (string, error)
	CodeGraphOptions func() codegraph.Options
	InGit            func(ctx context.Context, cwd string) bool
	StageName        func(stage int) string
	HasUI            func() bool
	Select           func(ctx context.Context, title string, options []string) (string, bool)
}

type Recorder struct {
	cfg       Config
	mu        sync.Mutex
	baselines map[string]checks.Report
}

func New(cfg Config) *Recorder {
	return &Recorder{cfg: cfg, baselines: map[string]checks.Report{}}
}

func (r *Recorder) evidenceDir(id string) string {
	return filepath.Join(r.cfg.Store.RunDir(id), evidenceDirRel)
}

func (r *Recorder) nextEvidenceSeq(id string) int {
	entries, err := r.cfg.Store.ReadDir(r.evidenceDir(id))
	if err != nil {
		return 1
	}
	next := 1
	for _, entry := range entries {
		prefix, _, ok := strings.Cut(entry.Name(), "-")
		if !ok {
			continue
		}
		number, err := strconv.Atoi(prefix)
		if err != nil {
			continue
		}
		if number >= next {
			next = number + 1
		}
	}
	return next
}

func (r *Recorder) writeEvidence(marker spec.Marker, rec evidenceRecord, summary string) (evidenceRecord, error) {
	if rec.ID == "" {
		rec.ID = fmt.Sprintf("ev-%d", r.nextEvidenceSeq(marker.ID))
	}
	if rec.Run == "" {
		rec.Run = marker.ID
	}
	name := fmt.Sprintf("%03d-%s", evidenceSeqOf(rec.ID), rec.Kind)
	dir := r.evidenceDir(marker.ID)
	data, err := json.Marshal(rec)
	if err != nil {
		return rec, err
	}
	if len(data) > evidenceJSONCap {
		rec.Timed = true
		// Pruning the stored copy must not mutate the in-memory baseline.
		if rec.Report != nil {
			report := *rec.Report
			report.Results = slices.Clone(report.Results)
			for i := range report.Results {
				report.Results[i].Tests = slices.Clone(report.Results[i].Tests)
			}
			rec.Report = &report
		}
		trimEvidence(&rec)
		if data, err = json.Marshal(rec); err != nil {
			return rec, err
		}
	}
	if len(data) > evidenceJSONCap {
		rec.Report = nil
		rec.Delta = nil
		rec.Coverage = nil
		if data, err = json.Marshal(rec); err != nil {
			return rec, err
		}
	}
	if err := r.cfg.Store.WriteFile(filepath.Join(dir, name+evidenceRecordExt), data, 0o600); err != nil {
		return rec, err
	}
	if err := r.cfg.Store.WriteFile(filepath.Join(dir, name+".md"), []byte(clipText(summary, evidenceSummaryCap)), 0o600); err != nil {
		return rec, err
	}
	return rec, nil
}

func (r *Recorder) RecordMutation(ctx context.Context, runID string, mutation toolloop.MutationResult) error {
	mutation.Old = clipText(mutation.Old, mutationSnippetCap)
	mutation.New = clipText(mutation.New, mutationSnippetCap)
	rec := evidenceRecord{ID: fmt.Sprintf("ev-%d", r.nextEvidenceSeq(runID)), Kind: evidenceKindMutation, Stage: r.cfg.StageName(workflow.StageExecute), Mutation: &mutation}
	if cwd, err := r.cfg.RunCwd(runID); err == nil && cwd != "" {
		rec.Tree, rec.Head = r.treeState(ctx, cwd)
	}
	_, err := r.writeEvidence(spec.Marker{ID: runID}, rec, "# "+rec.ID+" "+rec.Kind+"\n- stage: "+rec.Stage+"\n"+describeMutation(mutation))
	return err
}

func describeMutation(m toolloop.MutationResult) string {
	return fmt.Sprintf("- %s with %q changed to %q by %s: baseline %s, with break %s, %s, final rerun %s", m.Path, m.Old, m.New, m.Test, m.Baseline, m.Mutated, m.Restoration, m.Final)
}

func (r *Recorder) mutationEvidence(runID, tree string) (dirty, proofs []string) {
	for _, record := range r.recordsOfKind(runID, evidenceKindMutation) {
		switch {
		case record.Mutation == nil:
		case record.Mutation.Restoration == toolloop.RestorationFailed:
			dirty = append(dirty, "DIRTY WORKTREE: break_check did not restore "+record.Mutation.Path+", check that it no longer holds the break", describeMutation(*record.Mutation))
		case tree != "" && record.Tree == tree:
			proofs = append(proofs, describeMutation(*record.Mutation))
		}
	}
	if more := len(proofs) - reviewMutationCap; more > 0 {
		proofs = append([]string{fmt.Sprintf("- and %d earlier", more)}, proofs[more:]...)
	}
	if len(proofs) > 0 {
		proofs = append([]string{"Mutation checks:"}, proofs...)
	}
	return dirty, proofs
}

func evidenceSeqOf(id string) int {
	number, err := strconv.Atoi(strings.TrimPrefix(id, "ev-"))
	if err != nil || number < 1 {
		return 1
	}
	return number
}

func trimEvidence(rec *evidenceRecord) {
	if rec.Report != nil {
		for i := range rec.Report.Results {
			result := &rec.Report.Results[i]
			result.Stdout = ""
			result.Stderr = ""
			if len(result.Tests) > evidencePruneCap {
				result.Tests = result.Tests[:evidencePruneCap]
			}
			for j := range result.Tests {
				result.Tests[j].Output = ""
			}
			if len(result.Diags) > evidencePruneCap {
				result.Diags = result.Diags[:evidencePruneCap]
			}
			if len(result.Frames) > evidencePruneCap {
				result.Frames = result.Frames[:evidencePruneCap]
			}
		}
	}
	if rec.Coverage != nil {
		if len(rec.Coverage.CoveredLines) > evidencePruneCap {
			rec.Coverage.CoveredLines = rec.Coverage.CoveredLines[:evidencePruneCap]
		}
		if len(rec.Coverage.UncoveredLines) > evidencePruneCap {
			rec.Coverage.UncoveredLines = rec.Coverage.UncoveredLines[:evidencePruneCap]
		}
		if len(rec.Coverage.UncoveredDecls) > evidencePruneCap {
			rec.Coverage.UncoveredDecls = rec.Coverage.UncoveredDecls[:evidencePruneCap]
		}
	}
}

func clipText(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	return base.Head(text, limit) + "\n[truncated]"
}

func (r *Recorder) gitHead(ctx context.Context, cwd string) string {
	head, err := git.Open(cwd).Head(ctx)
	if err != nil {
		return ""
	}
	return head
}

func (r *Recorder) treeState(ctx context.Context, cwd string) (string, string) {
	head := r.gitHead(ctx, cwd)
	if head == "" {
		return "", ""
	}
	g := git.Open(cwd)
	entries, err := g.Status(ctx)
	if err != nil {
		return "", head
	}
	root, err := g.Toplevel(ctx)
	if err != nil {
		return "", head
	}
	agent, err := filepath.Rel(root, r.cfg.AgentDir)
	skip := err == nil && filepath.IsLocal(agent) && agent != "."
	h := sha256.New()
	for _, entry := range entries {
		if skip && strings.HasPrefix(entry.Path, filepath.ToSlash(agent)+"/") {
			continue
		}
		if err := ctx.Err(); err != nil {
			return "", head
		}
		path := filepath.Join(root, filepath.FromSlash(entry.Path))
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			if _, err := fmt.Fprintf(h, "deleted %q\n", entry.Path); err != nil {
				return "", head
			}
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return "", head
		}
		file, err := os.Open(path)
		if err != nil {
			return "", head
		}
		sum := sha256.New()
		_, readErr := io.Copy(sum, file)
		if closeErr := file.Close(); readErr != nil || closeErr != nil {
			return "", head
		}
		if _, err := fmt.Fprintf(h, "%c%c %q %q %v %x\n", entry.X, entry.Y, entry.Path, entry.From, info.Mode(), sum.Sum(nil)); err != nil {
			return "", head
		}
	}
	return head + "-" + hex.EncodeToString(h.Sum(nil))[:16], head
}

// A canceled invocation or a missing runner says nothing about HEAD.
// Reusing either would keep reporting it even after the tool was installed.
func reusableBaseline(report checks.Report) bool {
	return len(report.Results) > 0 && !slices.ContainsFunc(report.Results, checks.Result.Incomplete)
}

func (r *Recorder) rememberBaseline(cwd, head, commandKey string, report checks.Report) {
	if !reusableBaseline(report) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.baselines == nil {
		r.baselines = map[string]checks.Report{}
	}
	r.baselines[baselineKey(cwd, head, commandKey)] = report
}

func baselineKey(cwd, head, commandKey string) string {
	return cwd + "\x00" + head + "\x00" + commandKey
}

func baselineCommandKey(list []checks.Check) string {
	commands := commandsOf(list)
	slices.Sort(commands)
	sum := sha256.Sum256([]byte("v3\n" + strings.Join(commands, "\n")))
	return hex.EncodeToString(sum[:])[:16]
}

func (r *Recorder) lookupBaseline(runID, cwd, head, commandKey string) (checks.Report, bool) {
	if head == "" {
		return checks.Report{}, false
	}
	key := baselineKey(cwd, head, commandKey)
	r.mu.Lock()
	if r.baselines != nil {
		if report, ok := r.baselines[key]; ok {
			r.mu.Unlock()
			return report, true
		}
	}
	r.mu.Unlock()
	ids := []string{runID}
	if entries, err := r.cfg.Store.ReadDir(r.cfg.Store.RunsDir()); err == nil {
		for _, entry := range entries {
			if entry.IsDir() && entry.Name() != runID {
				ids = append(ids, entry.Name())
			}
		}
	}
	for _, id := range ids {
		if id != runID {
			data, err := r.cfg.Store.ReadFile(filepath.Join(r.cfg.Store.RunDir(id), "cwd.txt"))
			if err != nil || strings.TrimSpace(string(data)) != cwd {
				continue
			}
		}
		if report, ok := r.readBaseline(id, head, commandKey); ok {
			r.rememberBaseline(cwd, head, commandKey, report)
			return report, true
		}
	}
	return checks.Report{}, false
}

func (r *Recorder) readBaseline(id, head, commandKey string) (checks.Report, bool) {
	dir := r.evidenceDir(id)
	entries, err := r.cfg.Store.ReadDir(dir)
	if err != nil {
		return checks.Report{}, false
	}
	var best checks.Report
	found := false
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, "-"+evidenceKindBaseline+evidenceRecordExt) {
			continue
		}
		data, err := r.cfg.Store.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var rec evidenceRecord
		if err := json.Unmarshal(data, &rec); err != nil || rec.Head != head || rec.CommandKey != commandKey || rec.Report == nil || rec.Timed || !reusableBaseline(*rec.Report) {
			continue
		}
		best = *rec.Report
		found = true
	}
	return best, found
}

func (r *Recorder) approveProjectChecks(ctx context.Context, marker spec.Marker, list []checks.Check) (bool, error) {
	if !checks.HasProject(list) {
		return true, nil
	}
	path := filepath.Join(r.evidenceDir(marker.ID), evidenceApprovalName)
	if _, err := r.cfg.Store.Stat(path); err == nil {
		return true, nil
	}
	if marker.Stage != workflow.StageExecute {
		return false, nil
	}
	approved := true
	if r.cfg.HasUI != nil && r.cfg.HasUI() {
		choice, ok := r.cfg.Select(risk.With(ctx, risk.Medium), "Run project checks from .endmin/checks.json?", []string{approvalRunOption, approvalSkipOption})
		approved = ok && choice == approvalRunOption
	}
	if !approved {
		return false, nil
	}
	record, err := json.Marshal(map[string]any{"run": marker.ID, "checks": checks.Names(list), "approved": true})
	if err != nil {
		return false, err
	}
	if err := r.cfg.Store.WriteFile(path, record, 0o600); err != nil {
		return false, err
	}
	return true, nil
}

func (r *Recorder) impactedChecks(ctx context.Context, cwd string, list []checks.Check) []checks.Check {
	if !slices.ContainsFunc(list, func(check checks.Check) bool { return check.Kind == checks.CheckTest }) {
		return list
	}
	diff, err := r.cfg.PendingDiff(ctx, cwd)
	if err != nil || strings.TrimSpace(diff) == "" {
		return list
	}
	graph, err := codegraph.Build(ctx, cwd, r.cfg.CodeGraphOptions())
	if err != nil {
		return list
	}
	return checks.Focus{Root: cwd, Graph: r.cfg.CodeGraphOptions()}.Impacted(ctx, graph, diff, list)
}

func (r *Recorder) diffCoverage(ctx context.Context, cwd, profile string) *checks.DiffCoverageResult {
	diff, err := r.cfg.PendingDiff(ctx, cwd)
	if err != nil || strings.TrimSpace(diff) == "" {
		return nil
	}
	graph, err := codegraph.Build(ctx, cwd, r.cfg.CodeGraphOptions())
	if err != nil {
		return nil
	}
	result := checks.DiffCoverage(profile, diff, graph)
	return &result
}

func commandsOf(list []checks.Check) []string {
	out := make([]string, 0, len(list))
	for _, check := range list {
		command := strings.Join(check.Argv, " ")
		if check.Dir != "" {
			command = fmt.Sprintf("in %q: %s", check.Dir, command)
		}
		out = append(out, command)
	}
	return out
}

func (r *Recorder) WorkflowCheck(ctx context.Context, raw json.RawMessage) (adapter.ToolResult, error) {
	evidenceCfg := r.cfg.EvidenceConfig()
	if evidenceCfg.Enabled == nil || !*evidenceCfg.Enabled {
		return adapter.ToolResult{Text: ErrChecksDisabled}, nil
	}
	var params workflowCheckParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return adapter.ToolResult{}, err
	}
	wantCoverage := evidenceCfg.Coverage
	if params.Coverage != nil {
		wantCoverage = *params.Coverage
	}
	scope := strings.TrimSpace(params.Scope)
	if scope == "" {
		scope = scopeAll
	}
	if scope != scopeAll && scope != scopeImpacted {
		return adapter.ToolResult{}, errors.New(ErrCheckScope)
	}
	marker, ok := r.cfg.LiveMarker()
	if !ok {
		return adapter.ToolResult{}, errors.New(ErrNoActiveStage)
	}
	cwd, err := r.cfg.RunCwd(marker.ID)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	if strings.TrimSpace(cwd) == "" {
		return adapter.ToolResult{}, errors.New(ErrNoActiveStage)
	}
	if marker.Stage != workflow.StageExecute && evidenceCfg.PreExecuteChecks != nil && !*evidenceCfg.PreExecuteChecks {
		return adapter.ToolResult{Text: ErrPreExecuteChecks}, nil
	}
	detected, err := checks.Required(ctx, cwd)
	if err != nil {
		return adapter.ToolResult{Text: err.Error()}, nil
	}
	list, err := checks.Named(cwd, detected, params.Checks)
	if err != nil {
		return adapter.ToolResult{Text: err.Error() + "\n\n" + checks.Describe(detected)}, nil
	}
	if len(list) == 0 {
		return adapter.ToolResult{Text: checks.Describe(nil)}, nil
	}
	approved, err := r.approveProjectChecks(ctx, marker, list)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	if !approved {
		return adapter.ToolResult{Text: ErrProjectChecksDenied}, nil
	}
	names := checks.Names(list)
	if scope == scopeImpacted {
		list = r.impactedChecks(ctx, cwd, list)
	}

	opts := checks.Options{Coverage: wantCoverage, MaxCheckMS: evidenceCfg.MaxCheckMS, Env: r.cfg.Env}
	baselineOpts := opts
	baselineOpts.Baseline = true
	kind := evidenceKindCheck
	commandKey := baselineCommandKey(list)
	var report checks.Report
	var delta *checks.Delta
	var coverage *checks.DiffCoverageResult
	tree, head := r.treeState(ctx, cwd)
	if marker.Stage == workflow.StageExecute && !wantCoverage && tree != "" {
		for _, prev := range slices.Backward(r.checkRecords(marker.ID, tree, scope)) {
			if prev.Cwd != cwd || prev.CommandKey != commandKey || !slices.Equal(prev.Checks, names) {
				continue
			}
			if prev.Timed || prev.Report == nil || !reusableBaseline(*prev.Report) {
				break
			}
			return checkResult(prev, evidenceSummary(prev, *prev.Report, prev.Delta)), nil
		}
	}
	r.cfg.Emit(EventCheckStarted, CheckStartedData{Run: marker.ID, Stage: r.cfg.StageName(marker.Stage), Checks: checks.Names(list), Scope: scope})
	if marker.Stage != workflow.StageExecute {
		kind = evidenceKindBaseline
		cached, ok := r.lookupBaseline(marker.ID, cwd, head, commandKey)
		if strings.TrimSpace(head) == "" {
			report = checks.Run(ctx, cwd, list, opts)
			checks.ConsumeCoverage(&report)
			report.Cwd = cwd
		} else if ok && !wantCoverage {
			report = cached
		} else {
			runErr := snapshots.WithHead(ctx, r.cfg.AgentDir, cwd, r.cfg.Env, func(dir string) error {
				report = checks.Run(ctx, dir, list, baselineOpts)
				checks.ConsumeCoverage(&report)
				return ctx.Err()
			})
			if ctx.Err() != nil {
				return adapter.ToolResult{}, ctx.Err()
			}
			if runErr != nil {
				return adapter.ToolResult{Text: runErr.Error() + "\n\n" + checks.Describe(list)}, nil
			}
			report.Cwd = cwd
			if !wantCoverage {
				r.rememberBaseline(cwd, head, commandKey, report)
			}
		}
	} else {
		baseline, ok := r.lookupBaseline(marker.ID, cwd, head, commandKey)
		if !ok && strings.TrimSpace(head) != "" {
			var gathered checks.Report
			runErr := snapshots.WithHead(ctx, r.cfg.AgentDir, cwd, r.cfg.Env, func(dir string) error {
				gathered = checks.Run(ctx, dir, list, baselineOpts)
				checks.ConsumeCoverage(&gathered)
				return ctx.Err()
			})
			if ctx.Err() != nil {
				return adapter.ToolResult{}, ctx.Err()
			}
			if runErr == nil {
				gathered.Cwd = cwd
				baseline = gathered
				ok = true
				r.rememberBaseline(cwd, head, commandKey, gathered)
				baseRec := evidenceRecord{ID: fmt.Sprintf("ev-%d", r.nextEvidenceSeq(marker.ID)), Kind: evidenceKindBaseline, Run: marker.ID, Stage: r.cfg.StageName(marker.Stage), Cwd: cwd, Head: head, Tree: tree, Scope: scope, Checks: names, Commands: commandsOf(list), CommandKey: commandKey, Report: &gathered}
				if _, err := r.writeEvidence(marker, baseRec, evidenceSummary(baseRec, gathered, nil)); err != nil {
					return adapter.ToolResult{}, err
				}
			}
		}
		report = checks.Run(ctx, cwd, list, opts)
		profile := checks.ConsumeCoverage(&report)
		if ok {
			compared := checks.Compare(baseline, report)
			compared = checks.ConfirmFlaky(ctx, cwd, r.cfg.Env, compared, report)
			delta = &compared
		}
		if wantCoverage && strings.TrimSpace(profile) != "" {
			coverage = r.diffCoverage(ctx, cwd, profile)
		}
	}
	if ctx.Err() != nil {
		return adapter.ToolResult{}, ctx.Err()
	}
	rec := evidenceRecord{ID: fmt.Sprintf("ev-%d", r.nextEvidenceSeq(marker.ID)), Kind: kind, Run: marker.ID, Stage: r.cfg.StageName(marker.Stage), Cwd: cwd, Head: head, Tree: tree, Scope: scope, Checks: names, Commands: commandsOf(list), CommandKey: commandKey, Report: &report, Delta: delta, Coverage: coverage}
	summary := evidenceSummary(rec, report, delta)
	stored, err := r.writeEvidence(marker, rec, summary)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	passed, failed := report.Counts()
	finished := CheckFinishedData{ID: stored.ID, Baseline: kind == evidenceKindBaseline, Passed: passed, Failed: failed}
	if delta != nil {
		finished.New = len(delta.New)
		finished.Unknown = len(delta.Unknown)
		finished.Fixed = len(delta.Fixed)
		finished.Flaky = len(delta.Flaky)
	}
	r.cfg.Emit(EventCheckFinished, finished)
	return checkResult(rec, summary), nil
}

func checkResult(rec evidenceRecord, text string) adapter.ToolResult {
	if rec.Delta != nil {
		text += "\n\n" + rec.Delta.Summary()
	}
	return adapter.ToolResult{Text: text + recordedMark + rec.ID}
}

// Recorded says whether a check's answer names the record it left.
func Recorded(res adapter.ToolResult) bool {
	return !res.IsError && strings.Contains(res.Text, recordedMark)
}

// Verification describes the run's latest check against the current tree.
func (r *Recorder) Verification(ctx context.Context, runID string) []string {
	record, ok := r.latestCheckRecord(runID)
	if !ok {
		return nil
	}
	return r.describeCheck(ctx, runID, record)
}

func evidenceSummary(rec evidenceRecord, report checks.Report, delta *checks.Delta) string {
	passed, failed := report.Counts()
	lines := []string{
		"# " + rec.ID + " " + rec.Kind,
		"- stage: " + rec.Stage,
		"- scope: " + rec.Scope,
		"- cwd: " + rec.Cwd,
	}
	if rec.Tree != "" {
		lines = append(lines, "- tree: "+rec.Tree)
	}
	if rec.Head != "" {
		lines = append(lines, "- head: "+rec.Head)
	}
	lines = append(lines, "- checks: "+strings.Join(checks.ReportNames(report), ", "))
	if rec.Kind == evidenceKindBaseline && rec.Head != "" {
		lines = append(lines, BaselineHeadNote)
	}
	lines = append(lines, fmt.Sprintf("- counts: checks=%d passed=%d failed=%d", len(report.Results), passed, failed))
	for _, command := range rec.Commands {
		lines = append(lines, "- command: "+command)
	}
	for _, result := range report.Results {
		for _, test := range result.Tests {
			if test.Action == projectcheck.ActionFail {
				lines = append(lines, "- fail "+result.Name+"/"+test.Name)
			}
		}
		for _, diag := range result.Diags {
			lines = append(lines, fmt.Sprintf("- fail %s %s:%d %s", result.Name, diag.File, diag.Line, diag.Msg))
		}
		if !result.Passed {
			for _, frame := range result.Frames {
				lines = append(lines, fmt.Sprintf("- frame %s:%d", frame.File, frame.Line))
			}
		}
		if result.Error != "" {
			lines = append(lines, "- error "+result.Name+" "+result.Error)
		}
		if !result.Passed && result.Error == "" && len(result.Diags) == 0 && !slices.ContainsFunc(result.Tests, func(test checks.TestResult) bool { return test.Action == projectcheck.ActionFail }) {
			if output := failureOutput(result); output != "" {
				lines = append(lines, "- output "+result.Name+"\n"+output)
			}
		}
	}
	if rec.Coverage != nil {
		lines = append(lines, fmt.Sprintf("- coverage: covered=%d uncovered=%d", len(rec.Coverage.CoveredLines), len(rec.Coverage.UncoveredLines)))
		for _, decl := range rec.Coverage.UncoveredDecls {
			lines = append(lines, fmt.Sprintf("- uncovered %s:%d %s", decl.File, decl.Line, decl.ID))
		}
	}
	if delta != nil {
		for _, failure := range delta.New {
			lines = append(lines, "- new "+checks.DescribeFailure(failure))
		}
		for _, failure := range delta.Unknown {
			lines = append(lines, "- unknown "+checks.DescribeFailure(failure))
		}
		for _, failure := range delta.Fixed {
			lines = append(lines, "- fixed "+checks.DescribeFailure(failure))
		}
		for _, name := range delta.Flaky {
			lines = append(lines, "- flaky "+name)
		}
	}
	return strings.Join(lines, "\n")
}

// failureOutput is what a failed check printed, the only account of a failure
// no parser understood, such as go build outside any module.
func failureOutput(result checks.Result) string {
	if text := strings.TrimSpace(result.Stderr); text != "" {
		return text
	}
	if text := strings.TrimSpace(result.Stdout); text != "" {
		return text
	}
	if result.TimedOut {
		return "timed out"
	}
	return strings.TrimSpace(result.Error)
}

func (r *Recorder) WorkflowEvidence(ctx context.Context, raw json.RawMessage) (adapter.ToolResult, error) {
	var params workflowEvidenceParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return adapter.ToolResult{}, err
	}
	marker, ok := r.cfg.LiveMarker()
	if !ok {
		return adapter.ToolResult{}, errors.New(ErrNoActiveStage)
	}
	dir := r.evidenceDir(marker.ID)
	entries, err := r.cfg.Store.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return adapter.ToolResult{Text: "No evidence records yet. Run workflow_check first."}, nil
		}
		return adapter.ToolResult{}, err
	}
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".md") {
			ids = append(ids, entry.Name())
		}
	}
	slices.Sort(ids)
	wanted := normalizeEvidenceID(params.ID)
	if wanted == "" {
		if len(ids) == 0 {
			return adapter.ToolResult{Text: "No evidence records yet. Run workflow_check first."}, nil
		}
		lines := make([]string, 0, len(ids))
		for _, name := range ids {
			lines = append(lines, strings.TrimSuffix(name, ".md"))
		}
		return adapter.ToolResult{Text: "evidence records:\n" + strings.Join(lines, "\n") + "\n\nRead one with workflow_evidence {id:\"ev-<n>\"}."}, nil
	}
	match := ""
	for _, name := range ids {
		base := strings.TrimSuffix(name, ".md")
		if base == wanted || strings.HasPrefix(base, wanted+"-") {
			match = base
			break
		}
	}
	if match == "" {
		return adapter.ToolResult{Text: "No evidence record matches " + params.ID + "."}, nil
	}
	summary, err := r.cfg.Store.ReadFile(filepath.Join(dir, match+".md"))
	if err != nil {
		return adapter.ToolResult{}, err
	}
	text := string(summary)
	if data, err := r.cfg.Store.ReadFile(filepath.Join(dir, match+evidenceRecordExt)); err == nil {
		text += "\n\n" + clipText(string(data), evidenceReadCap)
	}
	return adapter.ToolResult{Text: text}, nil
}

func normalizeEvidenceID(id string) string {
	trimmed := strings.ToLower(strings.TrimSpace(id))
	if trimmed == "" {
		return ""
	}
	trimmed = strings.TrimPrefix(trimmed, "ev-")
	trimmed = strings.TrimPrefix(trimmed, "ev")
	number, err := strconv.Atoi(trimmed)
	if err != nil || number <= 0 {
		return trimmed
	}
	return fmt.Sprintf("%03d", number)
}

func AppendReviewEvidence(task, text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return task
	}
	return task + fmt.Sprintf(ReviewEvidenceFmt, text)
}

func ReviewDiff(ctx context.Context, cwd string, paths []string) (string, error) {
	root, err := git.Open(cwd).Toplevel(ctx)
	if err != nil || root == "" {
		return "", errors.New(ErrReviewWorktree)
	}
	g := git.Open(root)
	untracked, err := g.Untracked(ctx, paths...)
	if err != nil {
		return "", err
	}
	if len(untracked) > 0 {
		return "", errors.New(ErrReviewUntracked)
	}
	diff, err := g.Diff(ctx, git.DiffOptions{From: "HEAD", Paths: paths})
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(diff) == "" || len(diff) > reviewDiffMaxBuffer {
		return "", errors.New(ErrReviewDiff)
	}
	return diff, nil
}

func ReadChangeNote(store workflow.Store, path string) (string, error) {
	data, err := store.ReadFile(path)
	if err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "", errors.New(ErrHandoffNoteSize)
	}
	return string(data), nil
}

func (r *Recorder) ReviewEvidenceFor(ctx context.Context, runID string) string {
	if runID == "" {
		if marker, ok := r.cfg.LiveMarker(); ok {
			runID = marker.ID
		}
	}
	if runID == "" {
		return ""
	}
	cwd, err := r.cfg.RunCwd(runID)
	if err != nil || strings.TrimSpace(cwd) == "" {
		return ""
	}
	cwd = strings.TrimSpace(cwd)
	var lines []string
	if diff, err := r.cfg.PendingDiff(ctx, cwd); err == nil && strings.TrimSpace(diff) != "" {
		if graph, err := codegraph.Build(ctx, cwd, r.cfg.CodeGraphOptions()); err == nil {
			impact := graph.DiffImpact(diff)
			lines = appendEvidenceDecls(lines, "Impacted declarations", impact.Decls, reviewEvidenceDeclCap)
			lines = appendEvidenceDecls(lines, "Reached tests", impact.Tests, reviewEvidenceTestCap)
		}
	}
	tree, _ := r.treeState(ctx, cwd)
	if record, ok := r.latestCheckRecord(runID); ok && tree != "" && record.Tree == tree {
		if record.Delta != nil {
			lines = append(lines, "Check delta: "+record.Delta.Summary())
		}
		if record.Coverage != nil && len(record.Coverage.UncoveredDecls) > 0 {
			lines = appendCoverageDecls(lines, record.Coverage.UncoveredDecls)
		}
	}
	dirty, proofs := r.mutationEvidence(runID, tree)
	return strings.Join(slices.Concat(dirty, lines, proofs), "\n")
}

func appendEvidenceDecls(lines []string, title string, decls []codegraph.Decl, limit int) []string {
	if len(decls) == 0 {
		return lines
	}
	lines = append(lines, title+":")
	for i, decl := range decls {
		if i >= limit {
			lines = append(lines, fmt.Sprintf("- and %d more", len(decls)-limit))
			break
		}
		lines = append(lines, fmt.Sprintf("- %s:%d %s", decl.File, decl.Line, decl.ID))
	}
	return lines
}

func appendCoverageDecls(lines []string, decls []checks.CoverageDecl) []string {
	lines = append(lines, "Uncovered changed declarations:")
	for i, decl := range decls {
		if i >= reviewEvidenceDeclCap {
			lines = append(lines, fmt.Sprintf("- and %d more", len(decls)-reviewEvidenceDeclCap))
			break
		}
		lines = append(lines, fmt.Sprintf("- %s:%d %s", decl.File, decl.Line, decl.ID))
	}
	return lines
}

func (r *Recorder) GateEnabled() bool {
	cfg := r.cfg.EvidenceConfig()
	return cfg.Enabled != nil && *cfg.Enabled && cfg.Gate != spec.GateOff
}

func (r *Recorder) GateMode() string {
	return r.cfg.EvidenceConfig().Gate
}

func (r *Recorder) Gate(ctx context.Context, marker spec.Marker, markdown string) ([]spec.Violation, error) {
	cwd, err := r.cfg.RunCwd(marker.ID)
	if err != nil || strings.TrimSpace(cwd) == "" {
		return nil, nil
	}
	cwd = strings.TrimSpace(cwd)
	if !r.cfg.InGit(ctx, cwd) {
		r.cfg.Emit(EventEvidence, EvidenceReportData{Stage: r.cfg.StageName(marker.Stage), Reasons: []string{evidenceGateSkip}})
		return nil, nil
	}
	detected, err := checks.Required(ctx, cwd)
	if err != nil {
		reason := ErrEvidenceOverride + ": " + err.Error()
		r.cfg.Emit(EventEvidence, EvidenceReportData{Stage: r.cfg.StageName(marker.Stage), Reasons: []string{reason}})
		if r.GateMode() == spec.GateStrict {
			return []spec.Violation{{Code: ViolationEvidence, Detail: reason}}, nil
		}
		return nil, nil
	}
	if len(detected) == 0 {
		r.cfg.Emit(EventEvidence, EvidenceReportData{Stage: r.cfg.StageName(marker.Stage), Reasons: []string{evidenceGateNoChecks}})
		return nil, nil
	}
	tree, _ := r.treeState(ctx, cwd)
	records := r.checkRecords(marker.ID, tree, scopeAll)
	wanted := checks.Names(detected)
	record, ok := pickCheckRecord(records, wanted)
	if !ok {
		return []spec.Violation{{Code: ViolationEvidence, Detail: evidenceGapDetail(records, wanted)}}, nil
	}
	if record.Delta == nil || len(record.Delta.New) == 0 {
		return nil, nil
	}
	body := SectionBody(markdown, DeviationsHeading)
	var missing []string
	for _, failure := range record.Delta.New {
		if failureMentioned(body, failure) {
			continue
		}
		missing = append(missing, checks.DescribeFailure(failure))
	}
	if len(missing) == 0 {
		return nil, nil
	}
	return []spec.Violation{{Code: ViolationEvidence, Detail: ErrEvidenceDeviations + ": " + strings.Join(missing, ", ")}}, nil
}

func pickCheckRecord(records []evidenceRecord, wanted []string) (evidenceRecord, bool) {
	for _, record := range slices.Backward(records) {
		if coversChecks(record.Checks, wanted) {
			return record, true
		}
	}
	return evidenceRecord{}, false
}

func evidenceGapDetail(records []evidenceRecord, wanted []string) string {
	if len(records) == 0 {
		return ErrEvidenceStale
	}
	missing := missingChecks(records[len(records)-1].Checks, wanted)
	if len(missing) == 0 {
		return ErrEvidenceStale
	}
	return ErrEvidencePartial + " (missing: " + strings.Join(missing, ", ") + ")"
}

func coversChecks(have, wanted []string) bool {
	if len(have) == 0 {
		return false
	}
	seen := make(map[string]bool, len(have))
	for _, name := range have {
		seen[name] = true
	}
	for _, name := range wanted {
		if !seen[name] {
			return false
		}
	}
	return true
}

func missingChecks(have, wanted []string) []string {
	seen := make(map[string]bool, len(have))
	for _, name := range have {
		seen[name] = true
	}
	missing := make([]string, 0, len(wanted))
	for _, name := range wanted {
		if !seen[name] {
			missing = append(missing, name)
		}
	}
	return missing
}

func (r *Recorder) checkRecords(runID, tree, scope string) []evidenceRecord {
	return slices.DeleteFunc(r.recordsOfKind(runID, evidenceKindCheck), func(record evidenceRecord) bool {
		return record.Scope != scope || record.Tree != tree
	})
}

func (r *Recorder) recordsOfKind(runID, kind string) []evidenceRecord {
	dir := r.evidenceDir(runID)
	entries, err := r.cfg.Store.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []evidenceRecord
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, "-"+kind+evidenceRecordExt) {
			continue
		}
		data, err := r.cfg.Store.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var record evidenceRecord
		if err := json.Unmarshal(data, &record); err != nil {
			continue
		}
		if record.Kind != kind {
			continue
		}
		out = append(out, record)
	}
	slices.SortStableFunc(out, func(a, b evidenceRecord) int { return evidenceSeqOf(a.ID) - evidenceSeqOf(b.ID) })
	return out
}

func (r *Recorder) LatestChecks(runID string) []adapter.Check {
	record, ok := r.latestCheckRecord(runID)
	if !ok || record.Report == nil {
		return nil
	}
	out := make([]adapter.Check, 0, len(record.Report.Results))
	for _, result := range record.Report.Results {
		check := adapter.Check{Command: checkCommand(result), Passed: result.Passed}
		if !result.Passed {
			check.Evidence = failureOutput(result)
		}
		out = append(out, check)
	}
	return out
}

func (r *Recorder) FailedTests(runID string) []projectcheck.TestID {
	record, ok := r.latestCheckRecord(runID)
	if !ok || record.Report == nil {
		return nil
	}
	var failed []projectcheck.TestID
	for _, result := range record.Report.Results {
		for _, test := range result.Tests {
			if test.Action == projectcheck.ActionFail {
				id := projectcheck.TestID{Dir: result.Dir, Package: test.Pkg, Name: test.Name}
				if test.Pkg == "" && len(result.Argv) > 0 {
					id.Runner = result.Argv[0]
				}
				failed = append(failed, id)
			}
		}
	}
	return failed
}

func (r *Recorder) NewFailures(runID string) int {
	record, ok := r.latestCheckRecord(runID)
	if !ok || record.Delta == nil {
		return 0
	}
	return len(record.Delta.New)
}

func checkCommand(result checks.Result) string {
	if len(result.Argv) == 0 {
		return result.Name
	}
	return strings.Join(result.Argv, " ")
}

func (r *Recorder) latestCheckRecord(runID string) (evidenceRecord, bool) {
	records := r.recordsOfKind(runID, evidenceKindCheck)
	if len(records) == 0 {
		return evidenceRecord{}, false
	}
	return records[len(records)-1], true
}

func failureMentioned(body string, failure checks.Failure) bool {
	switch {
	case failure.Name != "":
		return strings.Contains(body, failure.Name)
	case failure.File != "":
		return strings.Contains(body, failure.File)
	default:
		return strings.Contains(body, failure.Msg)
	}
}

func SectionBody(markdown, heading string) string {
	var body []string
	current := false
	inFence := false
	for line := range strings.SplitSeq(markdown, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			if current {
				body = append(body, line)
			}
			continue
		}
		if !inFence && strings.HasPrefix(trimmed, "## ") {
			if current {
				break
			}
			current = strings.EqualFold(strings.TrimSpace(trimmed[3:]), heading)
			continue
		}
		if current {
			body = append(body, line)
		}
	}
	return strings.Join(body, "\n")
}

func (r *Recorder) WorkingChecks(ctx context.Context, runID string, data []byte) []string {
	var record evidenceRecord
	if err := json.Unmarshal(data, &record); err != nil || record.Kind != evidenceKindCheck || record.Run != runID {
		return []string{"UNKNOWN check record is invalid. Run workflow_check again."}
	}
	return r.describeCheck(ctx, runID, record)
}

func (r *Recorder) describeCheck(ctx context.Context, runID string, record evidenceRecord) []string {
	if record.Timed || record.Report == nil || len(record.Report.Results) == 0 {
		return []string{"INCOMPLETE " + record.ID + ". Run workflow_check again."}
	}
	cwd, err := r.cfg.RunCwd(runID)
	complete := false
	state := "UNKNOWN workspace. Previous results for"
	if err == nil && cwd != "" && record.Tree != "" {
		if tree, _ := r.treeState(ctx, cwd); tree != "" {
			if tree != record.Tree || cwd != record.Cwd {
				state = "STALE workspace changed. Previous results for"
			} else {
				state = "CURRENT workspace"
				if record.Scope == scopeAll {
					detected, err := checks.Required(ctx, cwd)
					complete = err == nil && len(detected) > 0 && coversChecks(record.Checks, checks.Names(detected)) && !slices.ContainsFunc(record.Report.Results, checks.Result.Incomplete)
				}
			}
		}
	}
	items := []string{state + " " + record.ID + " scope=" + record.Scope}
	if !complete {
		items = append(items, "PENDING full verification")
	}
	if record.Delta != nil {
		items = append(items, record.Delta.Summary())
	}
	var passed []string
	for _, result := range record.Report.Results {
		name := result.Name
		if result.Dir != "" {
			name += " (" + result.Dir + ")"
		}
		switch {
		case result.Incomplete():
			items = append(items, "INCOMPLETE "+name)
		case !result.Passed:
			items = append(items, "FAIL "+name)
			for _, test := range result.Tests {
				if test.Action == projectcheck.ActionFail {
					items = append(items, name+" "+test.Pkg+" "+test.Name)
				}
			}
			for _, diag := range result.Diags {
				items = append(items, fmt.Sprintf("%s:%d %s", diag.File, diag.Line, diag.Msg))
			}
		default:
			passed = append(passed, "PASS "+name)
		}
	}
	return append(items, passed...)
}
