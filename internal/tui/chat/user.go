package chat

import (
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
		style := i.common.Styles.Chat.UserMessage
		body := i.md.Render(i.text, max(w-2, 1))
		return common.FillBlock(style.Render(body), style, w)
	})
}
