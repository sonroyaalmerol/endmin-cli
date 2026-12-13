package dialog

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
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
	width = common.WidthOr(width)
	total := min(width, styles.DialogMaxWidth)
	inner := common.InnerWidth(total, a.st.Dialog.View)
	help := collapseHints(inner, a.Hint)
	return Frame(a.st, width, Chrome{Title: a.Prompt, Help: help}, func(inner int) string {
		lines := make([]string, 0, 2)
		if a.Doc != "" {
			lines = append(lines, common.FitBlock(a.st.Base.Dim.Width(inner).Render(a.Doc), inner))
		}
		if a.err != "" {
			lines = append(lines, common.Fit(a.st.Base.Error.Render(a.err), inner))
		}
		return strings.Join(lines, "\n")
	})
}
