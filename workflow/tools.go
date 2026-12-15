package workflow

import (
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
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
	return workflow.SortedTools(h.tools.enabled())
}

func (h *Host) stageInfo() (int, string) {
	if marker, ok := workflow.StageMarker(h); ok {
		return marker.Stage, workflow.StageName(marker.Stage)
	}
	return -1, workflow.StageName(-1)
}

func (h *Host) hasKnowledgeMap() bool {
	if h.driver == nil {
		return false
	}
	marker, ok := workflow.StageMarker(h)
	if !ok {
		return false
	}
	return h.driver.HasKnowledgeMap(marker.ID)
}

func (h *Host) inactiveTool(name string) string {
	stage, label := h.stageInfo()
	allowed := h.ActiveTools()
	reason := fmt.Sprintf("%s: %s", ErrInactiveTool.Error(), name)
	return workflow.RefusalText(reason, label, allowed, workflow.NextStep(name, stage, allowed))
}
