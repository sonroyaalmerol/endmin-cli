package evidence

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/checks"
)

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
