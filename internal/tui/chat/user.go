package chat

import (
	"charm.land/lipgloss/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
)

type UserItem struct {
	base
	text string
}

func NewUserItem(c *common.Common, md *common.Markdown, text string) *UserItem {
	item := &UserItem{base: newBase(c, md, ""), text: text}
	item.final = true
	return item
}

func (i *UserItem) GroupRole() GroupRole {
	return RoleReset
}

func (i *UserItem) Kind() string {
	return "user"
}

func (i *UserItem) Text() string {
	return i.text
}

func (i *UserItem) Render(width int) string {
	return i.render(width, func(w int) string {
		return i.md.Render(i.text, w)
	})
}

func (i *UserItem) Panel() lipgloss.Style {
	return i.common.Styles.Chat.UserMessage
}
