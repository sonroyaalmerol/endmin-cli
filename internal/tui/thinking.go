package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

type ThinkingItem struct {
	streamItem
	hidden   bool
	override *bool
}

func NewThinkingItem(c *Common, md *Markdown, model string) *ThinkingItem {
	return &ThinkingItem{streamItem: streamItem{chatBase: newBase(c, md, model)}}
}

func (i *ThinkingItem) GroupRole() GroupRole {
	return RoleMember
}

func (i *ThinkingItem) Kind() string {
	return "thinking"
}

func (i *ThinkingItem) SetHidden(hidden bool) {
	i.override = nil
	if i.hidden == hidden {
		return
	}
	i.hidden = hidden
	i.Bump()
}

func (i *ThinkingItem) Hidden() bool {
	if i.override != nil {
		return *i.override
	}
	return i.hidden
}

func (i *ThinkingItem) Toggle() bool {
	hidden := !i.hidden
	i.override = &hidden
	i.hidden = hidden
	i.Bump()
	return true
}

func (i *ThinkingItem) Restore(text string) *ThinkingItem {
	i.restore(text)
	return i
}

func (i *ThinkingItem) Render(width int) string {
	style := i.common.Styles.Chat.ThinkingText
	if i.hidden {
		return style.Render("Thinking…")
	}
	text := i.visible()
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return i.render(width, func(w int) string {
		return style.Render(ansi.Wrap(strings.TrimRight(text, "\n"), max(w, 1), ""))
	})
}
