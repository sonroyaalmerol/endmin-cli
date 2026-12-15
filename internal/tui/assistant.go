package tui

import (
	"strings"
	"unicode/utf8"
)

// streamItem is the streamed text both assistant and thinking items reveal a
// few runes per tick.
type streamItem struct {
	chatBase
	text  string
	shown int
}

func (s *streamItem) Text() string { return s.text }
func (s *streamItem) Shown() int   { return s.shown }

func (s *streamItem) SetShown(shown int) {
	if s.shown == shown {
		return
	}
	s.shown = shown
	s.Bump()
}

func (s *streamItem) Append(text string) {
	if text == "" {
		return
	}
	s.text += text
	s.Bump()
}

// restore fills the item with finished text that needs no reveal.
func (s *streamItem) restore(text string) {
	s.text = text
	s.shown = len(text)
	s.final = true
	s.Bump()
}

func (s *streamItem) RevealAll() {
	if s.shown != len(s.text) {
		s.shown = len(s.text)
		s.Bump()
	}
}

func (s *streamItem) RevealTick() {
	if s.shown >= len(s.text) {
		return
	}
	remaining := utf8.RuneCountInString(s.text[s.shown:])
	step := max(minRevealRunes, remaining/revealDivisor)
	for i := 0; i < step && s.shown < len(s.text); i++ {
		_, size := utf8.DecodeRuneInString(s.text[s.shown:])
		s.shown += max(size, 1)
	}
	s.Bump()
}

func (s *streamItem) Revealed() bool { return s.shown >= len(s.text) }

// visible is the revealed prefix of the text.
func (s *streamItem) visible() string { return s.text[:min(s.shown, len(s.text))] }

type AssistantItem struct {
	streamItem
}

func NewAssistantItem(c *Common, md *Markdown, model string) *AssistantItem {
	return &AssistantItem{streamItem{chatBase: newBase(c, md, model)}}
}

func (i *AssistantItem) GroupRole() GroupRole {
	return RoleMember
}

func (i *AssistantItem) Kind() string {
	return "assistant"
}

func (i *AssistantItem) Restore(text string) *AssistantItem {
	i.restore(text)
	return i
}

func (i *AssistantItem) Render(width int) string {
	text := i.visible()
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
