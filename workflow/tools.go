package workflow

import (
	"slices"

	"github.com/sonroyaalmerol/snry-ai-logic/mwp"
)

var nativeTools = []string{"read", "edit", "write", "bash", "ls", "grep", "find"}

func toolSets(desc mwp.Description) ([]string, []string) {
	all := append([]string(nil), nativeTools...)
	active := append([]string(nil), nativeTools...)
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
	h.toolsMu.Lock()
	defer h.toolsMu.Unlock()
	return append([]string(nil), h.all...)
}

func (h *Host) Active() []string {
	h.toolsMu.Lock()
	defer h.toolsMu.Unlock()
	return append([]string(nil), h.activeTools...)
}

func (h *Host) SetActive(names []string) {
	h.toolsMu.Lock()
	h.activeTools = append([]string(nil), names...)
	h.toolsMu.Unlock()
	h.emit(EventToolsUpdate, h.SessionID(), map[string]any{"tools": append([]string(nil), names...)})
}

func (h *Host) toolActive(name string) bool {
	h.toolsMu.Lock()
	defer h.toolsMu.Unlock()
	return slices.Contains(h.activeTools, name)
}

func (h *Host) toolKnown(name string) bool {
	h.toolsMu.Lock()
	defer h.toolsMu.Unlock()
	return slices.Contains(h.all, name)
}
