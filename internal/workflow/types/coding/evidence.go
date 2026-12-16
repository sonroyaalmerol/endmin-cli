package coding

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	ToolWorkflowCheck    = "workflow_check"
	ToolWorkflowEvidence = "workflow_evidence"

	ToolWorkflowCheckLabel    = "Run workflow checks"
	ToolWorkflowCheckDesc     = "Detect and run the repository's build, test and lint checks. scope impacted narrows Go tests to the tests reached by the pending diff; scope all runs every check. Outside Execute the checks run in a detached Git worktree at HEAD so the working tree stays untouched. coverage adds a Go coverage profile to test checks."
	ToolWorkflowEvidenceLabel = "Read workflow evidence"
	ToolWorkflowEvidenceDesc  = "List the evidence records captured in this run or read one by id (ev-<n>): the command, tree state, counts and failing names with path:line."

	EventCheckStarted  = "check_started"
	EventCheckFinished = "check_finished"
	EventEvidence      = "evidence_report"

	evidenceKindCheck      = "check"
	evidenceKindBaseline   = "baseline"
	evidenceKindTrace      = "trace"
	evidenceDirRel         = "evidence"
	evidenceApprovalName   = "approval.json"
	evidenceJSONCap        = 256 << 10
	evidenceSummaryCap     = 4 << 10
	evidenceReadCap        = 12 << 10
	evidenceTreeBuffer     = 32 << 20
	evidenceGitTimeout     = 20 * time.Second
	evidencePruneCap       = 64
	scopeAll               = "all"
	scopeImpacted          = "impacted"
	approvalRunOption      = "Run checks"
	approvalSkipOption     = "Skip checks"
	ErrCheckScope          = "scope must be impacted or all."
	ErrProjectChecksDenied = "Project checks from .endmin/checks.json need an approval and none was recorded; run workflow_check in Execute."
	ErrChecksDisabled      = "Evidence checks are disabled by the evidence.enabled config."
	ErrPreExecuteChecks    = "Pre-execute checks are disabled; run workflow_check in Execute."
)

type CheckStartedData struct {
	Run    string   `json:"run"`
	Stage  string   `json:"stage"`
	Checks []string `json:"checks"`
	Scope  string   `json:"scope"`
}

type CheckFinishedData struct {
	ID      string `json:"id"`
	Passed  int    `json:"passed"`
	Failed  int    `json:"failed"`
	New     int    `json:"new"`
	Unknown int    `json:"unknown"`
	Fixed   int    `json:"fixed"`
	Flaky   int    `json:"flaky"`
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
	ID         string                       `json:"id"`
	Kind       string                       `json:"kind"`
	Run        string                       `json:"run"`
	Stage      string                       `json:"stage"`
	Cwd        string                       `json:"cwd,omitempty"`
	Head       string                       `json:"head,omitempty"`
	Tree       string                       `json:"tree,omitempty"`
	Scope      string                       `json:"scope,omitempty"`
	Checks     []string                     `json:"checks,omitempty"`
	Commands   []string                     `json:"commands,omitempty"`
	CommandKey string                       `json:"commandKey,omitempty"`
	Timed      bool                         `json:"truncated,omitempty"`
	Report     *workflow.CheckReport        `json:"report,omitempty"`
	Delta      *workflow.CheckDelta         `json:"delta,omitempty"`
	Coverage   *workflow.DiffCoverageResult `json:"coverage,omitempty"`
}

func (e *Engine) evidenceDir(id string) string {
	return filepath.Join(e.store.RunDir(id), evidenceDirRel)
}

func (e *Engine) nextEvidenceSeq(id string) int {
	entries, err := e.store.ReadDir(e.evidenceDir(id))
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

func (e *Engine) writeEvidence(marker spec.Marker, rec evidenceRecord, summary string) (evidenceRecord, error) {
	if rec.ID == "" {
		rec.ID = fmt.Sprintf("ev-%d", e.nextEvidenceSeq(marker.ID))
	}
	if rec.Run == "" {
		rec.Run = marker.ID
	}
	base := fmt.Sprintf("%03d-%s", evidenceSeqOf(rec.ID), rec.Kind)
	dir := e.evidenceDir(marker.ID)
	data, err := json.Marshal(rec)
	if err != nil {
		return rec, err
	}
	if len(data) > evidenceJSONCap {
		rec.Timed = true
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
	if err := e.store.WriteFile(filepath.Join(dir, base+".json"), data, 0o600); err != nil {
		return rec, err
	}
	if err := e.store.WriteFile(filepath.Join(dir, base+".md"), []byte(clipText(summary, evidenceSummaryCap)), 0o600); err != nil {
		return rec, err
	}
	return rec, nil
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
	return text[:limit] + "\n[truncated]"
}

func (e *Engine) gitOut(ctx context.Context, cwd string, args ...string) (string, bool) {
	result, err := e.runner.Run(ctx, "git", args, RunOpts{Cwd: cwd, Timeout: evidenceGitTimeout, MaxBuffer: evidenceTreeBuffer}, nil)
	if err != nil || result.Code != 0 {
		return "", false
	}
	return result.Stdout, true
}

func (e *Engine) gitHead(ctx context.Context, cwd string) string {
	head, ok := e.gitOut(ctx, cwd, "rev-parse", "HEAD")
	if !ok {
		return ""
	}
	return strings.TrimSpace(head)
}

func (e *Engine) treeState(ctx context.Context, cwd string) (string, string) {
	head := e.gitHead(ctx, cwd)
	if head == "" {
		return "", ""
	}
	status, _ := e.gitOut(ctx, cwd, "status", "--porcelain", "-z")
	status = e.withoutAgentDir(cwd, status)
	diff, _ := e.gitOut(ctx, cwd, "--no-pager", "diff", "--no-color", "--no-ext-diff", "HEAD")
	sum := sha256.Sum256([]byte(status + "\x00" + diff))
	return head + "-" + hex.EncodeToString(sum[:])[:12], head
}

func (e *Engine) withoutAgentDir(cwd, status string) string {
	if status == "" || e.agentDir == "" {
		return status
	}
	rel, err := filepath.Rel(cwd, e.agentDir)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return status
	}
	prefix := filepath.ToSlash(rel) + "/"
	entries := strings.Split(status, "\x00")
	kept := entries[:0]
	for _, entry := range entries {
		path := entry
		if len(path) > 3 {
			path = path[3:]
		}
		if strings.HasPrefix(filepath.ToSlash(path), prefix) {
			continue
		}
		kept = append(kept, entry)
	}
	return strings.Join(kept, "\x00")
}

func (e *Engine) rememberBaseline(cwd, head, commandKey string, report workflow.CheckReport) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.baselines == nil {
		e.baselines = map[string]workflow.CheckReport{}
	}
	e.baselines[e.baselineKey(cwd, head, commandKey)] = report
}

func (e *Engine) baselineKey(cwd, head, commandKey string) string {
	return cwd + "\x00" + head + "\x00" + commandKey
}

func baselineCommandKey(list []workflow.Check) string {
	commands := commandsOf(list)
	slices.Sort(commands)
	sum := sha256.Sum256([]byte(strings.Join(commands, "\n")))
	return hex.EncodeToString(sum[:])[:16]
}

func (e *Engine) lookupBaseline(runID, cwd, head, commandKey string) (workflow.CheckReport, bool) {
	if head == "" {
		return workflow.CheckReport{}, false
	}
	key := e.baselineKey(cwd, head, commandKey)
	e.mu.Lock()
	if e.baselines != nil {
		if report, ok := e.baselines[key]; ok {
			e.mu.Unlock()
			return report, true
		}
	}
	e.mu.Unlock()
	ids := []string{runID}
	if entries, err := e.store.ReadDir(e.store.RunsDir()); err == nil {
		for _, entry := range entries {
			if entry.IsDir() && entry.Name() != runID {
				ids = append(ids, entry.Name())
			}
		}
	}
	for _, id := range ids {
		if id != runID {
			data, err := e.store.ReadFile(filepath.Join(e.store.RunDir(id), "cwd.txt"))
			if err != nil || strings.TrimSpace(string(data)) != cwd {
				continue
			}
		}
		if report, ok := e.readBaseline(id, head, commandKey); ok {
			e.rememberBaseline(cwd, head, commandKey, report)
			return report, true
		}
	}
	return workflow.CheckReport{}, false
}

func (e *Engine) readBaseline(id, head, commandKey string) (workflow.CheckReport, bool) {
	dir := e.evidenceDir(id)
	entries, err := e.store.ReadDir(dir)
	if err != nil {
		return workflow.CheckReport{}, false
	}
	var best workflow.CheckReport
	found := false
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, "-"+evidenceKindBaseline+".json") {
			continue
		}
		data, err := e.store.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var rec evidenceRecord
		if err := json.Unmarshal(data, &rec); err != nil || rec.Head != head || rec.CommandKey != commandKey || rec.Report == nil {
			continue
		}
		best = *rec.Report
		found = true
	}
	return best, found
}

func (e *Engine) approveProjectChecks(ctx context.Context, marker spec.Marker, list []workflow.Check) (bool, error) {
	if !workflow.HasProject(list) {
		return true, nil
	}
	path := filepath.Join(e.evidenceDir(marker.ID), evidenceApprovalName)
	if _, err := e.store.Stat(path); err == nil {
		return true, nil
	}
	if marker.Stage != workflow.StageExecute {
		return false, nil
	}
	approved := true
	if e.host != nil && e.host.HasUI() {
		choice, ok := e.host.Select(risk.With(ctx, risk.Medium), "Run project checks from .endmin/checks.json?", []string{approvalRunOption, approvalSkipOption})
		approved = ok && choice == approvalRunOption
	}
	if !approved {
		return false, nil
	}
	record, err := json.Marshal(map[string]any{"run": marker.ID, "checks": workflow.CheckNames(list), "approved": true})
	if err != nil {
		return false, err
	}
	if err := e.store.WriteFile(path, record, 0o600); err != nil {
		return false, err
	}
	return true, nil
}

func (e *Engine) impactedChecks(ctx context.Context, cwd string, list []workflow.Check) []workflow.Check {
	if !slices.ContainsFunc(list, func(check workflow.Check) bool { return check.Kind == workflow.CheckTest }) {
		return list
	}
	diff, err := e.pendingDiff(ctx, cwd)
	if err != nil || strings.TrimSpace(diff) == "" {
		return list
	}
	graph, err := workflow.BuildCodeGraph(ctx, cwd, e.codeGraphOptions())
	if err != nil {
		return list
	}
	return workflow.ImpactedChecks(graph, diff, list)
}

func (e *Engine) diffCoverage(ctx context.Context, cwd, profile string) *workflow.DiffCoverageResult {
	diff, err := e.pendingDiff(ctx, cwd)
	if err != nil || strings.TrimSpace(diff) == "" {
		return nil
	}
	graph, err := workflow.BuildCodeGraph(ctx, cwd, e.codeGraphOptions())
	if err != nil {
		return nil
	}
	result := workflow.DiffCoverage(profile, diff, graph)
	return &result
}

func commandsOf(list []workflow.Check) []string {
	out := make([]string, 0, len(list))
	for _, check := range list {
		out = append(out, strings.Join(check.Argv, " "))
	}
	return out
}

func (e *Engine) workflowCheck(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	evidenceCfg := e.cfg.Models.EvidenceConfig()
	if evidenceCfg.Enabled == nil || !*evidenceCfg.Enabled {
		return ToolResult{Text: ErrChecksDisabled}, nil
	}
	var params workflowCheckParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return ToolResult{}, err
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
		return ToolResult{}, errors.New(ErrCheckScope)
	}
	marker, ok := e.liveMarker()
	if !ok {
		return ToolResult{}, errors.New(ErrNoActiveStage)
	}
	cwd, err := e.runCwd(marker.ID)
	if err != nil {
		return ToolResult{}, err
	}
	if strings.TrimSpace(cwd) == "" {
		return ToolResult{}, errors.New(ErrNoActiveStage)
	}
	if marker.Stage != workflow.StageExecute && evidenceCfg.PreExecuteChecks != nil && !*evidenceCfg.PreExecuteChecks {
		return ToolResult{Text: ErrPreExecuteChecks}, nil
	}
	detected, err := workflow.DetectChecks(cwd)
	if err != nil {
		return ToolResult{Text: err.Error()}, nil
	}
	list, err := workflow.SelectChecks(detected, params.Checks)
	if err != nil {
		return ToolResult{Text: err.Error() + "\n\n" + workflow.DescribeChecks(detected)}, nil
	}
	if len(list) == 0 {
		return ToolResult{Text: workflow.DescribeChecks(nil)}, nil
	}
	approved, err := e.approveProjectChecks(ctx, marker, list)
	if err != nil {
		return ToolResult{}, err
	}
	if !approved {
		return ToolResult{Text: ErrProjectChecksDenied}, nil
	}
	names := workflow.CheckNames(list)
	if scope == scopeImpacted {
		list = e.impactedChecks(ctx, cwd, list)
	}
	e.emit(EventCheckStarted, CheckStartedData{Run: marker.ID, Stage: stageName(marker.Stage), Checks: workflow.CheckNames(list), Scope: scope})
	opts := workflow.CheckOpts{Coverage: wantCoverage, MaxCheckMS: evidenceCfg.MaxCheckMS, Env: e.cfg.Env}
	kind := evidenceKindCheck
	commandKey := baselineCommandKey(list)
	var report workflow.CheckReport
	var delta *workflow.CheckDelta
	var coverage *workflow.DiffCoverageResult
	tree, head := e.treeState(ctx, cwd)
	if marker.Stage != workflow.StageExecute {
		kind = evidenceKindBaseline
		cached, ok := e.lookupBaseline(marker.ID, cwd, head, commandKey)
		if strings.TrimSpace(head) == "" {
			report = workflow.RunChecks(ctx, cwd, list, opts)
			workflow.ConsumeCoverage(&report)
			report.Cwd = cwd
		} else if ok && !wantCoverage {
			report = cached
		} else {
			runErr := snapshots.WithHead(ctx, e.agentDir, cwd, e.cfg.Env, func(dir string) error {
				report = workflow.RunChecks(ctx, dir, list, opts)
				workflow.ConsumeCoverage(&report)
				return nil
			})
			if runErr != nil {
				return ToolResult{Text: runErr.Error() + "\n\n" + workflow.DescribeChecks(list)}, nil
			}
			report.Cwd = cwd
			if !wantCoverage {
				e.rememberBaseline(cwd, head, commandKey, report)
			}
		}
	} else {
		baseline, ok := e.lookupBaseline(marker.ID, cwd, head, commandKey)
		if !ok && strings.TrimSpace(head) != "" {
			var gathered workflow.CheckReport
			runErr := snapshots.WithHead(ctx, e.agentDir, cwd, e.cfg.Env, func(dir string) error {
				gathered = workflow.RunChecks(ctx, dir, list, opts)
				workflow.ConsumeCoverage(&gathered)
				return nil
			})
			if runErr == nil {
				gathered.Cwd = cwd
				baseline = gathered
				ok = true
				e.rememberBaseline(cwd, head, commandKey, gathered)
				baseRec := evidenceRecord{ID: fmt.Sprintf("ev-%d", e.nextEvidenceSeq(marker.ID)), Kind: evidenceKindBaseline, Run: marker.ID, Stage: stageName(marker.Stage), Cwd: cwd, Head: head, Tree: tree, Scope: scope, Checks: names, Commands: commandsOf(list), CommandKey: commandKey, Report: &gathered}
				if _, err := e.writeEvidence(marker, baseRec, evidenceSummary(baseRec, gathered, nil)); err != nil {
					return ToolResult{}, err
				}
			}
		}
		report = workflow.RunChecks(ctx, cwd, list, opts)
		profile := workflow.ConsumeCoverage(&report)
		if ok {
			compared := workflow.CompareChecks(baseline, report)
			compared = workflow.ConfirmFlaky(ctx, cwd, e.cfg.Env, compared, report)
			delta = &compared
		}
		if wantCoverage && strings.TrimSpace(profile) != "" {
			coverage = e.diffCoverage(ctx, cwd, profile)
		}
	}
	rec := evidenceRecord{ID: fmt.Sprintf("ev-%d", e.nextEvidenceSeq(marker.ID)), Kind: kind, Run: marker.ID, Stage: stageName(marker.Stage), Cwd: cwd, Head: head, Tree: tree, Scope: scope, Checks: names, Commands: commandsOf(list), CommandKey: commandKey, Report: &report, Delta: delta, Coverage: coverage}
	summary := evidenceSummary(rec, report, delta)
	stored, err := e.writeEvidence(marker, rec, summary)
	if err != nil {
		return ToolResult{}, err
	}
	passed, failed := report.Counts()
	finished := CheckFinishedData{ID: stored.ID, Passed: passed, Failed: failed}
	if delta != nil {
		finished.New = len(delta.New)
		finished.Unknown = len(delta.Unknown)
		finished.Fixed = len(delta.Fixed)
		finished.Flaky = len(delta.Flaky)
	}
	e.emit(EventCheckFinished, finished)
	text := summary
	if delta != nil {
		text += "\n\n" + delta.Summary()
	}
	return ToolResult{Text: llm.ClipToolText(text + "\n\nevidence: " + stored.ID)}, nil
}

func evidenceSummary(rec evidenceRecord, report workflow.CheckReport, delta *workflow.CheckDelta) string {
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
	lines = append(lines, "- checks: "+strings.Join(workflow.ReportNames(report), ", "))
	lines = append(lines, fmt.Sprintf("- counts: checks=%d passed=%d failed=%d", len(report.Results), passed, failed))
	for _, command := range rec.Commands {
		lines = append(lines, "- command: "+command)
	}
	for _, result := range report.Results {
		for _, test := range result.Tests {
			if test.Action == "fail" {
				lines = append(lines, "- fail "+result.Name+"/"+test.Name)
			}
		}
		for _, diag := range result.Diags {
			lines = append(lines, fmt.Sprintf("- fail %s %s:%d %s", result.Name, diag.File, diag.Line, diag.Msg))
		}
		for _, frame := range result.Frames {
			lines = append(lines, fmt.Sprintf("- frame %s:%d", frame.File, frame.Line))
		}
		if result.Error != "" {
			lines = append(lines, "- error "+result.Name+" "+result.Error)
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
			lines = append(lines, "- new "+workflow.DescribeFailure(failure))
		}
		for _, failure := range delta.Unknown {
			lines = append(lines, "- unknown "+workflow.DescribeFailure(failure))
		}
		for _, failure := range delta.Fixed {
			lines = append(lines, "- fixed "+workflow.DescribeFailure(failure))
		}
		for _, name := range delta.Flaky {
			lines = append(lines, "- flaky "+name)
		}
	}
	return strings.Join(lines, "\n")
}

func (e *Engine) workflowEvidence(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var params workflowEvidenceParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return ToolResult{}, err
	}
	marker, ok := e.liveMarker()
	if !ok {
		return ToolResult{}, errors.New(ErrNoActiveStage)
	}
	dir := e.evidenceDir(marker.ID)
	entries, err := e.store.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ToolResult{Text: "No evidence records yet. Run workflow_check first."}, nil
		}
		return ToolResult{}, err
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
			return ToolResult{Text: "No evidence records yet. Run workflow_check first."}, nil
		}
		lines := make([]string, 0, len(ids))
		for _, name := range ids {
			lines = append(lines, strings.TrimSuffix(name, ".md"))
		}
		return ToolResult{Text: llm.ClipToolText("evidence records:\n" + strings.Join(lines, "\n") + "\n\nRead one with workflow_evidence {id:\"ev-<n>\"}.")}, nil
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
		return ToolResult{Text: "No evidence record matches " + params.ID + "."}, nil
	}
	summary, err := e.store.ReadFile(filepath.Join(dir, match+".md"))
	if err != nil {
		return ToolResult{}, err
	}
	text := string(summary)
	if data, err := e.store.ReadFile(filepath.Join(dir, match+".json")); err == nil {
		text += "\n\n" + clipText(string(data), evidenceReadCap)
	}
	return ToolResult{Text: llm.ClipToolText(text)}, nil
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

const (
	HandoffLimit        = 4096
	reviewDiffMaxBuffer = 48 * 1024
	reviewMaxPaths      = 16
)

func AppendReviewEvidence(task, evidence string) string {
	evidence = strings.TrimSpace(evidence)
	if evidence == "" {
		return task
	}
	if len(evidence) > ReviewEvidenceCap {
		evidence = evidence[:ReviewEvidenceCap] + "\n[truncated]"
	}
	return task + fmt.Sprintf(ReviewEvidenceFmt, evidence)
}

func ReviewDiff(ctx context.Context, runner Runner, cwd string, paths []string) (string, error) {
	if len(paths) == 0 || len(paths) > reviewMaxPaths || slices.ContainsFunc(paths, func(path string) bool { return !SourcePath(path) }) {
		return "", errors.New(ErrReviewPaths)
	}
	opts := RunOpts{Cwd: cwd, Timeout: 5 * time.Second, MaxBuffer: reviewDiffMaxBuffer}
	root, err := runner.Run(ctx, "git", []string{"rev-parse", "--show-toplevel"}, opts, nil)
	if err != nil {
		return "", err
	}
	if root.Code != 0 || strings.TrimSpace(root.Stdout) == "" {
		return "", errors.New(ErrReviewWorktree)
	}
	opts.Cwd = strings.TrimSpace(root.Stdout)
	untracked, err := runner.Run(ctx, "git", append([]string{"--literal-pathspecs", "ls-files", "--others", "-z", "--"}, paths...), opts, nil)
	if err != nil {
		return "", err
	}
	if untracked.Code != 0 || untracked.Stdout != "" {
		return "", errors.New(ErrReviewUntracked)
	}
	diff, err := runner.Run(ctx, "git", append([]string{"--literal-pathspecs", "diff", "--no-ext-diff", "--no-textconv", "--no-color", "HEAD", "--"}, paths...), opts, nil)
	if err != nil {
		return "", err
	}
	if diff.Code != 0 || diff.Truncated || strings.TrimSpace(diff.Stdout) == "" {
		return "", errors.New(ErrReviewDiff)
	}
	return diff.Stdout, nil
}

func ReadChangeNote(store workflow.Store, path string) (string, error) {
	data, err := store.ReadFile(path)
	if err != nil {
		return "", err
	}
	if len(data) > HandoffLimit {
		return clipRunes(string(data), HandoffLimit) + "\n[cut short]", nil
	}
	if len(data) == 0 {
		return "", errors.New(ErrHandoffNoteSize)
	}
	return string(data), nil
}

const (
	reviewEvidenceCap     = 4 << 10
	reviewEvidenceDeclCap = 12
	reviewEvidenceTestCap = 8
)

func (e *Engine) reviewEvidenceFor(ctx context.Context, runID string) string {
	if runID == "" {
		if marker, ok := e.liveMarker(); ok {
			runID = marker.ID
		}
	}
	if runID == "" {
		return ""
	}
	cwd, err := e.runCwd(runID)
	if err != nil || strings.TrimSpace(cwd) == "" {
		return ""
	}
	cwd = strings.TrimSpace(cwd)
	var lines []string
	if diff, err := e.pendingDiff(ctx, cwd); err == nil && strings.TrimSpace(diff) != "" {
		if graph, err := workflow.BuildCodeGraph(ctx, cwd, e.codeGraphOptions()); err == nil {
			impact := graph.DiffImpact(diff)
			lines = appendEvidenceDecls(lines, "Impacted declarations", impact.Decls, reviewEvidenceDeclCap)
			lines = appendEvidenceDecls(lines, "Reached tests", impact.Tests, reviewEvidenceTestCap)
		}
	}
	if record, ok := e.latestCheckRecord(runID); ok {
		if record.Delta != nil {
			lines = append(lines, "Check delta: "+record.Delta.Summary())
		}
		if record.Coverage != nil && len(record.Coverage.UncoveredDecls) > 0 {
			lines = appendCoverageDecls(lines, record.Coverage.UncoveredDecls)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return clipText(strings.Join(lines, "\n"), reviewEvidenceCap)
}

func appendEvidenceDecls(lines []string, title string, decls []workflow.Decl, limit int) []string {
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

func appendCoverageDecls(lines []string, decls []workflow.CoverageDecl) []string {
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

const ReviewChangeLimit = 2

type ReviewLoop struct {
	mu      sync.Mutex
	changes map[string]int
}

func NewReviewLoop() *ReviewLoop {
	return &ReviewLoop{changes: map[string]int{}}
}

func (l *ReviewLoop) Record(runID string, outcome spec.Outcome) int {
	if l == nil || runID == "" || outcome != spec.OutcomeChanges {
		return l.Changes(runID)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.changes == nil {
		l.changes = map[string]int{}
	}
	l.changes[runID]++
	return l.changes[runID]
}

func (l *ReviewLoop) Changes(runID string) int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.changes[runID]
}

func (l *ReviewLoop) Exhausted(runID string) bool {
	return l.Changes(runID) > ReviewChangeLimit
}

func (l *ReviewLoop) Reset(runID string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.changes, runID)
}

const (
	ViolationEvidence = spec.ViolationCode("evidence")

	ErrEvidenceStale      = "no full workflow_check run matches the current workspace; run workflow_check scope=all"
	ErrEvidencePartial    = "the latest workflow_check scope=all run did not cover every detected check; run workflow_check scope=all"
	ErrEvidenceDeviations = "new failures not addressed in Deviations"
	ErrEvidenceOverride   = "the detected checks could not be read; fix .endmin/checks.json"
	evidenceGateSkip      = "not a Git repository; the evidence gate was skipped"
	evidenceGateNoChecks  = "no checks detected; the evidence gate was skipped"
	deviationsHeading     = "Deviations"
)

func (e *Engine) evidenceGateEnabled() bool {
	cfg := e.cfg.Models.EvidenceConfig()
	return cfg.Enabled != nil && *cfg.Enabled && cfg.Gate != spec.GateOff
}

func (e *Engine) evidenceGateMode() string {
	return e.cfg.Models.EvidenceConfig().Gate
}

func (e *Engine) evidenceGate(ctx context.Context, marker spec.Marker, markdown string) ([]spec.Violation, error) {
	cwd, err := e.runCwd(marker.ID)
	if err != nil || strings.TrimSpace(cwd) == "" {
		return nil, nil
	}
	cwd = strings.TrimSpace(cwd)
	if !e.inGit(ctx, cwd) {
		e.emit(EventEvidence, EvidenceReportData{Stage: stageName(marker.Stage), Reasons: []string{evidenceGateSkip}})
		return nil, nil
	}
	detected, err := workflow.DetectChecks(cwd)
	if err != nil {
		reason := ErrEvidenceOverride + ": " + err.Error()
		e.emit(EventEvidence, EvidenceReportData{Stage: stageName(marker.Stage), Reasons: []string{reason}})
		if e.evidenceGateMode() == spec.GateStrict {
			return []spec.Violation{{Code: ViolationEvidence, Detail: reason}}, nil
		}
		return nil, nil
	}
	if len(detected) == 0 {
		e.emit(EventEvidence, EvidenceReportData{Stage: stageName(marker.Stage), Reasons: []string{evidenceGateNoChecks}})
		return nil, nil
	}
	tree, _ := e.treeState(ctx, cwd)
	records := e.checkRecords(marker.ID, tree)
	wanted := workflow.CheckNames(detected)
	record, ok := pickCheckRecord(records, wanted)
	if !ok {
		return []spec.Violation{{Code: ViolationEvidence, Detail: evidenceGapDetail(records, wanted)}}, nil
	}
	if record.Delta == nil || len(record.Delta.New) == 0 {
		return nil, nil
	}
	body := sectionBody(markdown, deviationsHeading)
	var missing []string
	for _, failure := range record.Delta.New {
		if failureMentioned(body, failure) {
			continue
		}
		missing = append(missing, workflow.DescribeFailure(failure))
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

func (e *Engine) checkRecords(runID, tree string) []evidenceRecord {
	dir := e.evidenceDir(runID)
	entries, err := e.store.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []evidenceRecord
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, "-"+evidenceKindCheck+".json") {
			continue
		}
		data, err := e.store.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var record evidenceRecord
		if err := json.Unmarshal(data, &record); err != nil {
			continue
		}
		if record.Kind != evidenceKindCheck || record.Scope != scopeAll || record.Tree != tree {
			continue
		}
		out = append(out, record)
	}
	slices.SortStableFunc(out, func(a, b evidenceRecord) int { return evidenceSeqOf(a.ID) - evidenceSeqOf(b.ID) })
	return out
}

func (e *Engine) latestCheckRecord(runID string) (evidenceRecord, bool) {
	dir := e.evidenceDir(runID)
	entries, err := e.store.ReadDir(dir)
	if err != nil {
		return evidenceRecord{}, false
	}
	var best evidenceRecord
	bestSeq := -1
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, "-"+evidenceKindCheck+".json") {
			continue
		}
		data, err := e.store.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var record evidenceRecord
		if err := json.Unmarshal(data, &record); err != nil {
			continue
		}
		if record.Kind != evidenceKindCheck {
			continue
		}
		seq := evidenceSeqOf(record.ID)
		if seq > bestSeq {
			best = record
			bestSeq = seq
		}
	}
	return best, bestSeq >= 0
}

func failureMentioned(body string, failure workflow.CheckFailure) bool {
	switch {
	case failure.Name != "":
		return strings.Contains(body, failure.Name)
	case failure.File != "":
		return strings.Contains(body, failure.File)
	default:
		return strings.Contains(body, failure.Msg)
	}
}

func sectionBody(markdown, heading string) string {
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
