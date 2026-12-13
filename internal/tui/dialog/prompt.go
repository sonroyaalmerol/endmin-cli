package dialog

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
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
	press, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return ActionNone{}
	}
	km := DefaultKeyMap()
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
	width = common.WidthOr(width)
	total := min(width, styles.DialogMaxWidth)
	inner := common.InnerWidth(total, p.st.Dialog.View)
	title := strings.Join(common.WrapRows(p.Title, inner), "\n")
	return Frame(p.st, width, Chrome{Title: title}, func(int) string {
		return ""
	})
}
