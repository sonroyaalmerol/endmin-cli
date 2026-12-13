package chat

import "github.com/sonroyaalmerol/endmin-cli/internal/tui/common"

type HeaderItem struct {
	base
	text string
}

func NewHeaderItem(c *common.Common, md *common.Markdown, text string) *HeaderItem {
	item := &HeaderItem{base: newBase(c, md, ""), text: text}
	item.final = true
	return item
}

func (i *HeaderItem) GroupRole() GroupRole {
	return RoleNeutral
}

func (i *HeaderItem) Kind() string {
	return "header"
}

func (i *HeaderItem) Text() string {
	return i.text
}

func (i *HeaderItem) SetText(text string) {
	if i.text == text {
		return
	}
	i.text = text
	i.Bump()
}

func (i *HeaderItem) Render(width int) string {
	return i.render(width, func(w int) string {
		return common.FitBlock(i.text, w)
	})
}
