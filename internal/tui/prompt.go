package tui

import (
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

type Prompt struct {
	st    *Styles
	id    string
	Title string
	Value func() string
}

func NewPrompt(st *Styles, id, title string) *Prompt {
	return &Prompt{st: st, id: id, Title: title}
}

func (p *Prompt) ID() string {
	return p.id
}

func (p *Prompt) HandleMsg(msg tea.Msg) DialogAction {
	press, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return ActionNone{}
	}
	km := DefaultDialogKeyMap()
	switch {
	case key.Matches(press, km.Select):
		value := ""
		if p.Value != nil {
			value = p.Value()
		}
		return ActionAnswer{ID: p.id, Value: value}
	case key.Matches(press, km.Cancel):
		return ActionAnswer{ID: p.id, Cancel: true}
	}
	return ActionNone{}
}

func (p *Prompt) Render(width int) string {
	return DialogFrame(p.st, width, DialogChrome{Title: p.Title, WrapTitle: true}, func(int) string {
		return ""
	})
}
