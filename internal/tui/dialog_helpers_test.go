package tui

import "github.com/sonroyaalmerol/endmin-cli/internal/tui/dialog"

func askTop(m Model) *dialog.Ask {
	ask, _ := m.ui.overlay.Top().(*dialog.Ask)
	return ask
}

func topDialogID(m Model) string {
	d := m.ui.overlay.Top()
	if d == nil {
		return ""
	}
	return d.ID()
}
