package workflow

import (
	"slices"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp"
)

var nativeTools = []string{"read", "edit", "write", "bash", "ls", "grep", "find"}

func toolSets(desc mwp.Description) ([]string, []string) {
	all := slices.Clone(nativeTools)
	active := slices.Clone(nativeTools)
	for _, spec := range desc.Tools {
		if !slices.Contains(all, spec.Name) {
			all = append(all, spec.Name)
		}
		if spec.DefaultActive == nil || *spec.DefaultActive {
			if !slices.Contains(active, spec.Name) {
				active = append(active, spec.Name)
			}
		}
	}
	for _, name := range mwp.ResearchWebTools {
		if !slices.Contains(all, name) {
			all = append(all, name)
		}
	}
	for _, name := range mwp.ResearchListTools {
		if !slices.Contains(all, name) {
			all = append(all, name)
		}
	}
	return all, active
}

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
