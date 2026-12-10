package workflow

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
)

func (s Store) Kickoff(id string, stage int, extra []string) (string, error) {
	if !ValidStage(stage) {
		return "", fmt.Errorf("invalid stage %d", stage)
	}
	prior := ""
	if stage > 0 {
		prior = fmt.Sprintf(KickoffPriorHandoffFmt, s.ArtifactPath(id, stage-1))
	}
	notes, err := s.stageNotes(id)
	if err != nil {
		return "", err
	}
	var recoveries []string
	var overrides []string
	var earlier string
	var fastStop string
	for _, p := range notes {
		base := filepath.Base(p)
		switch {
		case strings.HasPrefix(base, "recovery-"):
			recoveries = append(recoveries, p)
		case base == "overrides.md":
			overrides = append(overrides, p)
		case base == "prior.md" && earlier == "":
			earlier = p
		case base == "fast-stop.md":
			fastStop = p
		}
	}
	parts := []string{
		fmt.Sprintf(
			KickoffHeadFmt,
			Stages[stage].Label,
			id,
			s.ContractPath(stage),
			filepath.Join(s.RunDir(id), "task.md"),
			prior,
		),
	}
	if len(recoveries) > 0 {
		parts = append(parts, fmt.Sprintf(KickoffRecoveryFmt, strings.Join(recoveries, ", ")))
	}
	if earlier != "" {
		parts = append(parts, fmt.Sprintf(KickoffPriorRunFmt, earlier))
	}
	if fastStop != "" {
		parts = append(parts, fmt.Sprintf(KickoffFastStopFmt, fastStop))
	}
	if len(overrides) > 0 {
		parts = append(parts, fmt.Sprintf(KickoffOverridesFmt, overrides[0]))
	}
	if stage >= StageDesign {
		index := filepath.Join(s.RunDir(id), "knowledge", "index.md")
		if _, err := s.Stat(index); err == nil {
			parts = append(parts, fmt.Sprintf(KickoffKnowledgeFmt, index))
		}
	}
	parts = append(parts, fmt.Sprintf(KickoffStoreFmt, s.Workspace()))
	if stageSchema, ok := pipeline.Lookup(pipeline.StageID(Stages[stage].Name)); ok {
		parts = append(parts, fmt.Sprintf(KickoffOutcomesFmt, strings.Join(stageSchema.OutcomeEnum(), ", ")))
	}
	parts = append(parts, KickoffTail)
	for _, line := range extra {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, " "), nil
}
