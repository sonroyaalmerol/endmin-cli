package evidence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/checks"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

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
