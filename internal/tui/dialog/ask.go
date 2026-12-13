package dialog

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

type Ask struct {
	st       *styles.Styles
	id       string
	Prompt   string
	Doc      string
	Hint     string
	Secret   bool
	Validate func(string) error
	Value    func() string
	err      string
}

func NewAsk(st *styles.Styles, id, prompt string, secret bool) *Ask {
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

func (a *Ask) HandleMsg(msg tea.Msg) Action {
	press, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return ActionNone{}
	}
	km := DefaultKeyMap()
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
	lines := []string{a.st.Base.Accent.Bold(true).Render(a.Prompt)}
	if a.Doc != "" {
		lines = append(lines, a.st.Base.Dim.Width(width).Render(a.Doc))
	}
	if a.Hint != "" {
		lines = append(lines, a.st.Base.Dim.Render(a.Hint))
	}
	if a.err != "" {
		lines = append(lines, a.st.Base.Error.Render(a.err))
	}
	return strings.Join(lines, "\n")
}
