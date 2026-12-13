package chat

import (
	"strings"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
)

type revealState struct {
	shown int
}

func (r *revealState) complete(text string) bool {
	if r.shown == len(text) {
		return false
	}
	r.shown = len(text)
	return true
}

func (r *revealState) advance(text string) bool {
	if r.shown >= len(text) {
		return false
	}
	remaining := utf8.RuneCountInString(text[r.shown:])
	step := max(minRevealRunes, remaining/revealDivisor)
	for i := 0; i < step && r.shown < len(text); i++ {
		_, size := utf8.DecodeRuneInString(text[r.shown:])
		if size <= 0 {
			size = 1
		}
		r.shown += size
	}
	return true
}

func (r *revealState) visible(text string) string {
	if r.shown < len(text) {
		return text[:r.shown]
	}
	return text
}

func (r *revealState) revealed(text string) bool {
	return r.shown >= len(text)
}

type AssistantItem struct {
	base
	revealState
	text string
}

func NewAssistantItem(c *common.Common, md *common.Markdown, model string) *AssistantItem {
	return &AssistantItem{base: newBase(c, md, model)}
}

func (i *AssistantItem) GroupRole() GroupRole {
	return RoleMember
}

func (i *AssistantItem) Kind() string {
	return "assistant"
}

func (i *AssistantItem) Text() string {
	return i.text
}

func (i *AssistantItem) Shown() int {
	return i.shown
}

func (i *AssistantItem) SetShown(shown int) {
	if i.shown == shown {
		return
	}
	i.shown = shown
	i.Bump()
}

func (i *AssistantItem) Append(text string) {
	if text == "" {
		return
	}
	i.text += text
	i.Bump()
}

func (i *AssistantItem) Restore(text string) *AssistantItem {
	i.text = text
	i.shown = len(text)
	i.final = true
	i.Bump()
	return i
}

func (i *AssistantItem) Render(width int) string {
	text := i.visible(i.text)
	if text == "" {
		return ""
	}
	return i.render(width, func(w int) string {
		if !i.final && len(text) > liveRenderBytes {
			return i.md.Render(liveTail(text), w)
		}
		return i.md.Render(text, w)
	})
}

func (i *AssistantItem) RevealAll() {
	if i.complete(i.text) {
		i.Bump()
	}
}

func (i *AssistantItem) RevealTick() {
	if i.advance(i.text) {
		i.Bump()
	}
}

func (i *AssistantItem) Revealed() bool {
	return i.revealed(i.text)
}

func liveTail(text string) string {
	if len(text) <= liveRenderBytes {
		return text
	}
	start := len(text) - liveTailBytes
	if boundary := paragraphBoundary(text, start); boundary >= 0 {
		start = boundary
	}
	return text[start:]
}

func paragraphBoundary(text string, start int) int {
	fence := false
	for i := 0; i < len(text); {
		end := strings.IndexByte(text[i:], '\n')
		if end < 0 {
			return -1
		}
		end += i
		if strings.HasPrefix(strings.TrimSpace(text[i:end]), "```") {
			fence = !fence
		}
		if !fence && end >= start && strings.TrimSpace(text[i:end]) == "" {
			return end + 1
		}
		i = end + 1
	}
	return -1
}
