package chat

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	stylepkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/style"
)

type Revealer interface {
	RevealAll()
	RevealTick()
	Revealed() bool
}

type Finalizable interface {
	ListFinalizable
	SetFinal(bool)
	CanFinalize() bool
}

type Paneled interface {
	Panel() lipgloss.Style
}

var itemSeq atomic.Uint64

func newID() string {
	return fmt.Sprintf("chat-%d", itemSeq.Add(1))
}

type cachedRender struct {
	width   int
	version uint64
	text    string
	valid   bool
}

func (c *cachedRender) render(width int, version uint64, build func(int) string) string {
	width = stylepkg.WidthOr(width)
	if c.valid && c.width == width && c.version == version {
		return c.text
	}
	c.text = build(width)
	c.width = width
	c.version = version
	c.valid = true
	return c.text
}

type Base struct {
	*Versioned
	common *Common
	md     *Markdown
	id     string
	final  bool
	cache  cachedRender
}

func (b *Base) releaseRender() { b.cache = cachedRender{} }

func NewBase(c *Common, md *Markdown) Base {
	return Base{Versioned: &Versioned{}, common: c, md: md, id: newID()}
}

func (b *Base) ID() string {
	return b.id
}

func (b *Base) Final() bool {
	return b.final
}

func (b *Base) SetFinal(value bool) {
	if b.final == value {
		return
	}
	b.final = value
	b.Bump()
}

func (b *Base) CanFinalize() bool {
	return true
}

func (b *Base) render(width int, build func(int) string) string {
	return b.cache.render(width, b.Version(), build)
}

type streamItem struct {
	Base
	text  string
	shown int
	buf   []byte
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
	if len(s.buf) != len(s.text) {
		s.buf = append(make([]byte, 0, 2*(len(s.text)+len(text))), s.text...)
	}
	s.buf = append(s.buf, text...)
	s.text = borrow.Own(s.buf)
	s.Bump()
}

func (s *streamItem) SetFinal(value bool) {
	if value && cap(s.buf) > len(s.text)+len(s.text)/8 {
		s.text, s.buf = strings.Clone(s.text), nil
	}
	s.Base.SetFinal(value)
}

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

func (s *streamItem) visible() string { return s.text[:min(s.shown, len(s.text))] }

type AssistantItem struct {
	streamItem
	live liveMarkdown
}

func NewAssistantItem(c *Common, md *Markdown) *AssistantItem {
	return &AssistantItem{streamItem: streamItem{Base: NewBase(c, md)}}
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
		body := i.md.Render(text, max(w-markerCols, 1))
		if i.final {
			i.live = liveMarkdown{}
		}
		return hang(i.common.Styles.Base.Text.Render(AssistantMarker), body)
	})
}

const (
	AssistantMarker = "●"
	ThinkingMarker  = "✻"
	markerCols      = 2
)

func hang(marker, block string) string {
	lines := strings.Split(block, "\n")
	first := slices.IndexFunc(lines, func(line string) bool { return strings.TrimSpace(ansi.Strip(line)) != "" })
	if first < 0 {
		return block
	}
	lines = lines[first:]
	pad := strings.Repeat(" ", markerCols)
	for n, line := range lines {
		if n == 0 {
			lines[n] = marker + " " + line
		} else if line != "" {
			lines[n] = pad + line
		}
	}
	return strings.Join(lines, "\n")
}

type ThinkingItem struct {
	streamItem
	class    string
	hidden   bool
	override *bool
}

func NewThinkingItem(c *Common, md *Markdown) *ThinkingItem {
	return &ThinkingItem{streamItem: streamItem{Base: NewBase(c, md)}}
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
		return hang(i.common.Styles.Base.Dim.Render(ThinkingMarker), style.Render(ansi.Wrap(strings.TrimRight(text, "\n"), max(w-markerCols, 1), "")))
	})
}

type UserItem struct {
	Base
	text string
}

func NewUserItem(c *Common, md *Markdown, text string) *UserItem {
	item := &UserItem{Base: NewBase(c, md), text: text}
	item.final = true
	return item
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

type NoticeItem struct {
	Base
	level    string
	text     string
	rendered string
}

func NewNoticeItem(c *Common, md *Markdown, level, text, rendered string) *NoticeItem {
	item := &NoticeItem{Base: NewBase(c, md), level: level, text: text, rendered: rendered}
	item.final = true
	return item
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
			return stylepkg.FitBlock(i.rendered, w)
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
		for line := range strings.SplitSeq(stylepkg.Hang(prefix, source, width), "\n") {
			lines = append(lines, style.Render(line))
		}
		prefix = hang
	}
	return strings.Join(lines, "\n")
}

const (
	IndentCols        = 2
	BlockGap          = 1
	DefaultHeight     = 24
	LiveMinRows       = 3
	EditorMaxRows     = 10
	CompleterMaxRows  = 8
	EditorPromptWidth = 2
)
