package chat

import (
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
)

type NoticeItem struct {
	base
	level    string
	text     string
	rendered string
}

func NewNoticeItem(c *common.Common, md *common.Markdown, level, text, rendered string) *NoticeItem {
	item := &NoticeItem{base: newBase(c, md, ""), level: level, text: text, rendered: rendered}
	item.final = true
	return item
}

func (i *NoticeItem) GroupRole() GroupRole {
	return RoleNeutral
}

func (i *NoticeItem) Kind() string {
	return "notice"
}

func (i *NoticeItem) Text() string {
	return i.text
}

func (i *NoticeItem) Level() string {
	return i.level
}

func (i *NoticeItem) Render(width int) string {
	return i.render(width, func(w int) string {
		if i.rendered != "" {
			return i.rendered
		}
		return i.body(w)
	})
}

func (i *NoticeItem) body(width int) string {
	st := i.common.Styles
	marker := "• "
	style := st.Chat.NoticeInfo
	switch i.level {
	case "success":
		marker = "✓ "
		style = st.Base.Success
	case "warning":
		marker = "! "
		style = st.Chat.NoticeWarn
	case "error":
		marker = "✗ "
		style = st.Chat.NoticeError
	}
	body := max(width-ansi.StringWidth(marker), 1)
	lines := make([]string, 0, 4)
	for _, source := range strings.Split(i.text, "\n") {
		for _, line := range strings.Split(ansi.Wrap(source, body, ""), "\n") {
			if len(lines) == 0 {
				lines = append(lines, style.Render(marker+line))
				continue
			}
			lines = append(lines, style.Render("  "+line))
		}
	}
	return strings.Join(lines, "\n")
}
