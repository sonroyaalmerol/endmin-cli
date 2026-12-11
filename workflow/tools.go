package workflow

import (
	"fmt"

	endminworkflow "github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func (h *Host) All() []string {
	return h.tools.all()
}

func (h *Host) Active() []string {
	return h.tools.enabled()
}

func (h *Host) SetActive(names []string) {
	h.tools.setEnabled(names)
	h.emit(EventToolsUpdate, h.SessionID(), map[string]any{"tools": append([]string(nil), names...)})
}

func (h *Host) toolActive(name string) bool {
	return h.tools.isEnabled(name)
}

func (h *Host) toolKnown(name string) bool {
	return h.tools.isKnown(name)
}

func (h *Host) ActiveTools() []string {
	return endminworkflow.SortedTools(h.tools.enabled())
}

func (h *Host) stageInfo() (int, string) {
	if marker, ok := endminworkflow.StageMarker(h); ok {
		return marker.Stage, endminworkflow.StageName(marker.Stage)
	}
	return -1, endminworkflow.StageName(-1)
}

func (h *Host) hasKnowledgeMap() bool {
	if h.engine == nil {
		return false
	}
	marker, ok := endminworkflow.StageMarker(h)
	if !ok {
		return false
	}
	return h.engine.HasKnowledgeMap(marker.ID)
}

func (h *Host) inactiveTool(name string) string {
	stage, label := h.stageInfo()
	allowed := h.ActiveTools()
	reason := fmt.Sprintf("%s: %s", ErrInactiveTool.Error(), name)
	return endminworkflow.RefusalText(reason, label, allowed, endminworkflow.NextStep(name, stage, allowed))
}
