package tui

import "github.com/sonroyaalmerol/endmin-cli/internal/tui/dialog"

func askTop(m Model) *dialog.Ask {
	ask, _ := m.app.overlay.Top().(*dialog.Ask)
	return ask
}

func topDialogID(m Model) string {
	d := m.app.overlay.Top()
	if d == nil {
		return ""
	}
	return d.ID()
}
