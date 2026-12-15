package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

type NoticeItem struct {
	chatBase
	level    string
	text     string
	rendered string
}

func NewNoticeItem(c *Common, md *Markdown, level, text, rendered string) *NoticeItem {
	item := &NoticeItem{chatBase: newBase(c, md, ""), level: level, text: text, rendered: rendered}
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
			return FitBlock(i.rendered, w)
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
	lines := make([]string, 0, 4)
	prefix := marker
	hang := strings.Repeat(" ", ansi.StringWidth(marker))
	for source := range strings.SplitSeq(i.text, "\n") {
		for line := range strings.SplitSeq(Hang(prefix, source, width), "\n") {
			lines = append(lines, style.Render(line))
		}
		prefix = hang
	}
	return strings.Join(lines, "\n")
}
