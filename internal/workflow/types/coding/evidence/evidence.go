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
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/checks"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/engine"
)

const (
	EventCheckStarted      = "check_started"
	EventCheckFinished     = "check_finished"
	EventEvidence          = "evidence_report"
	ErrNoActiveStage       = engine.ErrNoActiveStage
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
