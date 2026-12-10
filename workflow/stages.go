package workflow

import (
	"encoding/json"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/mwp"
)

const (
	ModeDefault     = "default"
	ModePlan        = "plan"
	ModeAcceptEdits = "accept-edits"
)

func modeForStage(stage int, live bool) string {
	if !live {
		return ModeDefault
	}
	if stage < mwp.StageExecute {
		return ModePlan
	}
	return ModeDefault
}

func stageOf(entries []mwp.Entry) (int, bool) {
	marker, ok := mwp.StageMarker(entrySet(entries))
	if !ok {
		return 0, false
	}
	return marker.Stage, true
}

func stageLabel(stage int, live bool) string {
	if !live {
		return ""
	}
	switch stage {
	case mwp.StageResearch:
		return "research"
	case mwp.StageDesign:
		return "design"
	case mwp.StagePlan:
		return "plan"
	case mwp.StageExecute:
		return "execute"
	}
	return ""
}

type entrySet []mwp.Entry

func (e entrySet) CustomEntries(customType string) []json.RawMessage {
	var out []json.RawMessage
	for _, entry := range e {
		if entry.Type == customType {
			out = append(out, slices.Clone(entry.Data))
		}
	}
	return out
}
