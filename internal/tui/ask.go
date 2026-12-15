package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

type Ask struct {
	st       *Styles
	id       string
	Prompt   string
	Doc      string
	Hint     string
	Secret   bool
	Validate func(string) error
	Value    func() string
	err      string
}

func NewAsk(st *Styles, id, prompt string, secret bool) *Ask {
	return &Ask{st: st, id: id, Prompt: prompt, Secret: secret}
}

func (a *Ask) ID() string {
	return a.id
}

func (a *Ask) Err() string {
	return a.err
}

func (a *Ask) SetErr(message string) {
	a.err = message
}

func (a *Ask) HandleMsg(msg tea.Msg) DialogAction {
	press, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return ActionNone{}
	}
	km := DefaultDialogKeyMap()
	switch {
	case key.Matches(press, km.Select):
		value := ""
		if a.Value != nil {
			value = a.Value()
		}
		if a.Validate != nil {
			if err := a.Validate(value); err != nil {
				a.err = err.Error()
				return ActionNone{}
			}
		}
		a.err = ""
		return ActionAnswer{ID: a.id, Value: value}
	case key.Matches(press, km.Cancel):
		return ActionAnswer{ID: a.id, Cancel: true}
	}
	return ActionNone{}
}

func (a *Ask) Render(width int) string {
	return DialogFrame(a.st, width, DialogChrome{Title: a.Prompt, Help: a.Hint}, func(inner int) string {
		lines := make([]string, 0, 2)
		if a.Doc != "" {
			lines = append(lines, FitBlock(a.st.Base.Dim.Width(inner).Render(a.Doc), inner))
		}
		if a.err != "" {
			lines = append(lines, Fit(a.st.Base.Error.Render(a.err), inner))
		}
		return strings.Join(lines, "\n")
	})
}
