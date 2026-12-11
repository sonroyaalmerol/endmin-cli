package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/checks"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

const (
	ViolationEvidence = pipeline.ViolationCode("evidence")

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
	return cfg.Enabled != nil && *cfg.Enabled && cfg.Gate != modelconfig.GateOff
}

func (e *Engine) evidenceGateMode() string {
	return e.cfg.Models.EvidenceConfig().Gate
}

func (e *Engine) evidenceGate(ctx context.Context, marker ports.Marker, markdown string) ([]pipeline.Violation, error) {
	cwd, err := e.runCwd(marker.ID)
	if err != nil || strings.TrimSpace(cwd) == "" {
		return nil, nil
	}
	cwd = strings.TrimSpace(cwd)
	if !e.inGit(ctx, cwd) {
		e.emit(EventEvidence, EvidenceReportData{Stage: stageName(marker.Stage), Reasons: []string{evidenceGateSkip}})
		return nil, nil
	}
	detected, err := checks.DetectWithError(cwd)
	if err != nil {
		reason := ErrEvidenceOverride + ": " + err.Error()
		e.emit(EventEvidence, EvidenceReportData{Stage: stageName(marker.Stage), Reasons: []string{reason}})
		if e.evidenceGateMode() == modelconfig.GateStrict {
			return []pipeline.Violation{{Code: ViolationEvidence, Detail: reason}}, nil
		}
		return nil, nil
	}
	if len(detected) == 0 {
		e.emit(EventEvidence, EvidenceReportData{Stage: stageName(marker.Stage), Reasons: []string{evidenceGateNoChecks}})
		return nil, nil
	}
	tree, _ := e.treeState(ctx, cwd)
	records := e.checkRecords(marker.ID, tree)
	wanted := checks.Names(detected)
	record, ok := pickCheckRecord(records, wanted)
	if !ok {
		return []pipeline.Violation{{Code: ViolationEvidence, Detail: evidenceGapDetail(records, wanted)}}, nil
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
		missing = append(missing, checks.DescribeFailure(failure))
	}
	if len(missing) == 0 {
		return nil, nil
	}
	return []pipeline.Violation{{Code: ViolationEvidence, Detail: ErrEvidenceDeviations + ": " + strings.Join(missing, ", ")}}, nil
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
