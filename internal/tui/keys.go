package tui

import "charm.land/bubbles/v2/key"

// EditorKeys are the keys of the composer. What else a key does is up to the
// daemon, which names an action for it.
type EditorKeys struct {
	Submit, Later, Newline, Yank, Paste, KillLine, KillToStart, DeleteWord key.Binding
	CursorUp, CursorDown, CursorPrev, CursorNext                           key.Binding
	PageUp, PageDown, Bottom, Accept, Quit, QuitEmpty, Suspend             key.Binding
}

var editorKeys = EditorKeys{
	Submit:      key.NewBinding(key.WithKeys("enter")),
	Later:       key.NewBinding(key.WithKeys("alt+enter", "ctrl+q")),
	Newline:     key.NewBinding(key.WithKeys("ctrl+j", "shift+enter")),
	Yank:        key.NewBinding(key.WithKeys("ctrl+y")),
	Paste:       key.NewBinding(key.WithKeys("ctrl+v")),
	KillLine:    key.NewBinding(key.WithKeys("ctrl+k")),
	KillToStart: key.NewBinding(key.WithKeys("ctrl+u")),
	DeleteWord:  key.NewBinding(key.WithKeys("ctrl+w", "alt+backspace")),
	CursorUp:    key.NewBinding(key.WithKeys("up")),
	CursorDown:  key.NewBinding(key.WithKeys("down")),
	CursorPrev:  key.NewBinding(key.WithKeys("ctrl+p")),
	CursorNext:  key.NewBinding(key.WithKeys("ctrl+n")),
	PageUp:      key.NewBinding(key.WithKeys("pgup")),
	PageDown:    key.NewBinding(key.WithKeys("pgdown")),
	Bottom:      key.NewBinding(key.WithKeys("ctrl+end")),
	Accept:      key.NewBinding(key.WithKeys("tab", "enter")),
	Quit:        key.NewBinding(key.WithKeys("ctrl+c")),
	QuitEmpty:   key.NewBinding(key.WithKeys("ctrl+d")),
	Suspend:     key.NewBinding(key.WithKeys("ctrl+z")),
}
