package dialog

import (
	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

type Prompt struct {
	st    *styles.Styles
	id    string
	Title string
	Value func() string
}

func NewPrompt(st *styles.Styles, id, title string) *Prompt {
	return &Prompt{st: st, id: id, Title: title}
}

func (p *Prompt) ID() string {
	return p.id
}

func (p *Prompt) HandleMsg(msg tea.Msg) Action {
	key, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return ActionNone{}
	}
	switch key.String() {
	case "enter":
		value := ""
		if p.Value != nil {
			value = p.Value()
		}
		return ActionAnswer{ID: p.id, Value: value}
	case "esc":
		return ActionAnswer{ID: p.id, Cancel: true}
	}
	return ActionNone{}
}

func (p *Prompt) Render(width int) string {
	return p.st.Base.Accent.Render(p.Title)
}
