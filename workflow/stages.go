package workflow

import (
	"encoding/json"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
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
	if stage < endmin.StageExecute {
		return ModePlan
	}
	return ModeDefault
}

func stageOf(entries []endmin.Entry) (int, bool) {
	marker, ok := endmin.StageMarker(entrySet(entries))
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
	case endmin.StageResearch:
		return "research"
	case endmin.StageDesign:
		return "design"
	case endmin.StagePlan:
		return "plan"
	case endmin.StageExecute:
		return "execute"
	}
	return ""
}

type entrySet []endmin.Entry

func (e entrySet) CustomEntries(customType string) []json.RawMessage {
	var out []json.RawMessage
	for _, entry := range e {
		if entry.Type == customType {
			out = append(out, slices.Clone(entry.Data))
		}
	}
	return out
}
