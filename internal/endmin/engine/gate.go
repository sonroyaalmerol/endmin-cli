package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/checks"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

const (
	ViolationEvidence = pipeline.ViolationCode("evidence")

	ErrEvidenceStale      = "no full workflow_check run matches the current workspace; run workflow_check scope=all"
	ErrEvidenceDeviations = "new failures not addressed in Deviations"
	evidenceGateSkip      = "not a Git repository; the evidence gate was skipped"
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
	tree, _ := e.treeState(ctx, cwd)
	record, ok := e.latestEvidenceRecord(marker.ID, evidenceKindCheck, scopeAll, tree)
	if !ok {
		return []pipeline.Violation{{Code: ViolationEvidence, Detail: ErrEvidenceStale}}, nil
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

func (e *Engine) latestEvidenceRecord(runID, kind, scope, tree string) (evidenceRecord, bool) {
	dir := e.evidenceDir(runID)
	entries, err := e.store.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return evidenceRecord{}, false
		}
		return evidenceRecord{}, false
	}
	var best evidenceRecord
	bestSeq := -1
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, "-"+kind+".json") {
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
		if record.Kind != kind || record.Scope != scope || record.Tree != tree {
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
	for _, line := range strings.Split(markdown, "\n") {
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
