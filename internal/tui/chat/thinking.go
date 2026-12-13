package chat

import (
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
)

type ThinkingItem struct {
	base
	revealState
	text     string
	hidden   bool
	override *bool
}

func NewThinkingItem(c *common.Common, md *common.Markdown, model string) *ThinkingItem {
	return &ThinkingItem{base: newBase(c, md, model)}
}

func (i *ThinkingItem) GroupRole() GroupRole {
	return RoleMember
}

func (i *ThinkingItem) Kind() string {
	return "thinking"
}

func (i *ThinkingItem) Text() string {
	return i.text
}

func (i *ThinkingItem) Shown() int {
	return i.shown
}

func (i *ThinkingItem) SetShown(shown int) {
	if i.shown == shown {
		return
	}
	i.shown = shown
	i.Bump()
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

func (i *ThinkingItem) Append(text string) {
	if text == "" {
		return
	}
	i.text += text
	i.Bump()
}

func (i *ThinkingItem) Restore(text string) *ThinkingItem {
	i.text = text
	i.shown = len(text)
	i.final = true
	i.Bump()
	return i
}

func (i *ThinkingItem) Render(width int) string {
	style := i.common.Styles.Chat.ThinkingText
	if i.hidden {
		return style.Render("Thinking…")
	}
	text := i.visible(i.text)
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return i.render(width, func(w int) string {
		return style.Render(ansi.Wrap(strings.TrimRight(text, "\n"), max(w, 1), ""))
	})
}

func (i *ThinkingItem) RevealAll() {
	if i.complete(i.text) {
		i.Bump()
	}
}

func (i *ThinkingItem) RevealTick() {
	if i.advance(i.text) {
		i.Bump()
	}
}

func (i *ThinkingItem) Revealed() bool {
	return i.revealed(i.text)
}
