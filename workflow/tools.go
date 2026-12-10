package workflow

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
