package tui

import (
	"charm.land/bubbles/v2/key"
)

type GlobalKeys struct {
	Interrupt      key.Binding
	Quit           key.Binding
	QuitEmpty      key.Binding
	FollowUp       key.Binding
	Dequeue        key.Binding
	SelectModel    key.Binding
	NextModel      key.Binding
	PrevModel      key.Binding
	CycleEffort    key.Binding
	SaveDefault    key.Binding
	ExpandTools    key.Binding
	ToggleThinking key.Binding
	Suspend        key.Binding
	ExternalEditor key.Binding
	ScrollUp       key.Binding
	ScrollDown     key.Binding
	Metrics        key.Binding
}

type EditorKeys struct {
	Submit        key.Binding
	Newline       key.Binding
	Tab           key.Binding
	Yank          key.Binding
	PasteImage    key.Binding
	KillLine      key.Binding
	KillToStart   key.Binding
	DeleteWord    key.Binding
	DeleteWordAlt key.Binding
	CursorUp      key.Binding
	CursorDown    key.Binding
	CursorPrev    key.Binding
	CursorNext    key.Binding
	HistoryPrev   key.Binding
	HistoryNext   key.Binding
}

type CompleterKeys struct {
	Prev     key.Binding
	Next     key.Binding
	PageUp   key.Binding
	PageDown key.Binding
	Accept   key.Binding
	Dismiss  key.Binding
}

type DialogKeys struct {
	DialogKeyMap
	Tab            key.Binding
	Space          key.Binding
	Reset          key.Binding
	ToggleProvider key.Binding
	SelectAll      key.Binding
	SelectNone     key.Binding
	MoveUp         key.Binding
	MoveDown       key.Binding
	Save           key.Binding
}

type KeyMap struct {
	Global    GlobalKeys
	Editor    EditorKeys
	Completer CompleterKeys
	Dialog    DialogKeys
}

var defaultKeys = newKeyMap()

func newKeyMap() KeyMap {
	return KeyMap{
		Global: GlobalKeys{
			Interrupt:      key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "abort")),
			Quit:           key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "clear or quit")),
			QuitEmpty:      key.NewBinding(key.WithKeys("ctrl+d"), key.WithHelp("ctrl+d", "quit")),
			FollowUp:       key.NewBinding(key.WithKeys("alt+enter", "ctrl+q")),
			Dequeue:        key.NewBinding(key.WithKeys("alt+up", "alt+q"), key.WithHelp("alt+up", "restore queued")),
			SelectModel:    key.NewBinding(key.WithKeys("ctrl+l"), key.WithHelp("ctrl+l", "choose the model")),
			NextModel:      key.NewBinding(key.WithKeys("ctrl+p"), key.WithHelp("ctrl+p / ctrl+shift+p", "cycle models")),
			PrevModel:      key.NewBinding(key.WithKeys("ctrl+shift+p", "alt+p")),
			CycleEffort:    key.NewBinding(key.WithKeys("shift+tab"), key.WithHelp("shift+tab", "cycle the effort")),
			SaveDefault:    key.NewBinding(key.WithKeys("ctrl+s"), key.WithHelp("ctrl+s", "save as default in /model or /effort")),
			ExpandTools:    key.NewBinding(key.WithKeys("ctrl+o"), key.WithHelp("ctrl+o", "toggle tools")),
			ToggleThinking: key.NewBinding(key.WithKeys("ctrl+t"), key.WithHelp("ctrl+t", "toggle thinking")),
			Suspend:        key.NewBinding(key.WithKeys("ctrl+z"), key.WithHelp("ctrl+z", "suspend")),
			ExternalEditor: key.NewBinding(key.WithKeys("ctrl+g"), key.WithHelp("ctrl+g", "external editor")),
			ScrollUp:       key.NewBinding(key.WithKeys("pgup"), key.WithHelp("pgup", "scroll up")),
			ScrollDown:     key.NewBinding(key.WithKeys("pgdown"), key.WithHelp("pgdown", "scroll down")),
			Metrics:        key.NewBinding(key.WithKeys("alt+m"), key.WithHelp("alt+m", "toggle metrics")),
		},
		Editor: EditorKeys{
			Submit:        key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "send")),
			Newline:       key.NewBinding(key.WithKeys("ctrl+j", "shift+enter"), key.WithHelp("shift+enter / ctrl+j", "newline")),
			Tab:           key.NewBinding(key.WithKeys("tab")),
			Yank:          key.NewBinding(key.WithKeys("ctrl+y")),
			PasteImage:    key.NewBinding(key.WithKeys("ctrl+v"), key.WithHelp("ctrl+v", "paste files, an image or text")),
			KillLine:      key.NewBinding(key.WithKeys("ctrl+k")),
			KillToStart:   key.NewBinding(key.WithKeys("ctrl+u")),
			DeleteWord:    key.NewBinding(key.WithKeys("ctrl+w")),
			DeleteWordAlt: key.NewBinding(key.WithKeys("alt+backspace")),
			CursorUp:      key.NewBinding(key.WithKeys("up")),
			CursorDown:    key.NewBinding(key.WithKeys("down")),
			CursorPrev:    key.NewBinding(key.WithKeys("ctrl+p")),
			CursorNext:    key.NewBinding(key.WithKeys("ctrl+n")),
			HistoryPrev:   key.NewBinding(key.WithKeys("up"), key.WithHelp("up / down", "history")),
			HistoryNext:   key.NewBinding(key.WithKeys("down")),
		},
		Completer: CompleterKeys{
			Prev:     key.NewBinding(key.WithKeys("up", "ctrl+p"), key.WithHelp("up", "previous")),
			Next:     key.NewBinding(key.WithKeys("down", "ctrl+n"), key.WithHelp("down", "next")),
			PageUp:   key.NewBinding(key.WithKeys("pgup")),
			PageDown: key.NewBinding(key.WithKeys("pgdown")),
			Accept:   key.NewBinding(key.WithKeys("tab", "enter"), key.WithHelp("tab", "accept")),
			Dismiss:  key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "dismiss")),
		},
		Dialog: DialogKeys{
			DialogKeyMap:   DefaultDialogKeyMap(),
			Tab:            key.NewBinding(key.WithKeys("tab")),
			Space:          key.NewBinding(key.WithKeys("space")),
			Reset:          key.NewBinding(key.WithKeys("ctrl+r")),
			ToggleProvider: key.NewBinding(key.WithKeys("ctrl+p")),
			SelectAll:      key.NewBinding(key.WithKeys("ctrl+a")),
			SelectNone:     key.NewBinding(key.WithKeys("ctrl+x")),
			MoveUp:         key.NewBinding(key.WithKeys("alt+up")),
			MoveDown:       key.NewBinding(key.WithKeys("alt+down")),
			Save:           key.NewBinding(key.WithKeys("ctrl+s")),
		},
	}
}

func DefaultKeyMap() KeyMap {
	return defaultKeys
}

func (k KeyMap) ShortHelp() []key.Binding {
	return []key.Binding{k.Global.Interrupt, k.Global.ExpandTools, k.Global.ToggleThinking, k.Global.Quit}
}

func (k KeyMap) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{k.Editor.Submit, k.Editor.Newline, k.Global.Interrupt, k.Global.Quit, k.Global.QuitEmpty},
		{k.Global.SelectModel, k.Global.NextModel, k.Global.PrevModel, k.Global.CycleEffort, k.Global.SaveDefault},
		{k.Global.ExpandTools, k.Global.ToggleThinking, k.Global.Suspend, k.Global.ExternalEditor, k.Editor.HistoryPrev},
		{k.Global.Metrics},
	}
}
