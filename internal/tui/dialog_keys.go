package tui

import "charm.land/bubbles/v2/key"

type DialogKeyMap struct {
	Up        key.Binding
	Down      key.Binding
	PageUp    key.Binding
	PageDown  key.Binding
	Select    key.Binding
	Cancel    key.Binding
	Backspace key.Binding
}

var dialogDefaultKeys = DialogKeyMap{
	Up:        key.NewBinding(key.WithKeys("up", "ctrl+p"), key.WithHelp("up", "up")),
	Down:      key.NewBinding(key.WithKeys("down", "ctrl+n"), key.WithHelp("down", "down")),
	PageUp:    key.NewBinding(key.WithKeys("pgup")),
	PageDown:  key.NewBinding(key.WithKeys("pgdown")),
	Select:    key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "select")),
	Cancel:    key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel")),
	Backspace: key.NewBinding(key.WithKeys("backspace")),
}

func DefaultDialogKeyMap() DialogKeyMap {
	return dialogDefaultKeys
}
