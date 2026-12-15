package tui

func askTop(m Model) *Ask {
	ask, _ := m.ui.overlay.Top().(*Ask)
	return ask
}

func topDialogID(m Model) string {
	d := m.ui.overlay.Top()
	if d == nil {
		return ""
	}
	return d.ID()
}
