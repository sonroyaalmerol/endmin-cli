package tui

import (
	"encoding/json"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type GroupRole int

const (
	RoleNeutral GroupRole = iota
	RoleReset
	RoleMember
)

type Modeled interface {
	Model() string
}

type Grouped interface {
	GroupRole() GroupRole
}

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

type hiddenSetter interface {
	SetHidden(bool)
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
	width = WidthOr(width)
	if c.valid && c.width == width && c.version == version {
		return c.text
	}
	c.text = build(width)
	c.width = width
	c.version = version
	c.valid = true
	return c.text
}

type chatBase struct {
	*Versioned
	common *Common
	md     *Markdown
	id     string
	model  string
	final  bool
	cache  cachedRender
}

// releaseRender drops the kept render: the transcript keeps the rows made
// from it, and a new width renders again.
func (b *chatBase) releaseRender() { b.cache = cachedRender{} }

func newBase(c *Common, md *Markdown, model string) chatBase {
	return chatBase{Versioned: &Versioned{}, common: c, md: md, id: newID(), model: model}
}

func (b *chatBase) ID() string {
	return b.id
}

func (b *chatBase) Model() string {
	return b.model
}

func (b *chatBase) Final() bool {
	return b.final
}

func (b *chatBase) SetFinal(value bool) {
	if b.final == value {
		return
	}
	b.final = value
	b.Bump()
}

func (b *chatBase) CanFinalize() bool {
	return true
}

func (b *chatBase) render(width int, build func(int) string) string {
	return b.cache.render(width, b.Version(), build)
}

// streamItem is the streamed text both assistant and thinking items reveal a
// few runes per tick.
type streamItem struct {
	chatBase
	text  string
	shown int
	// buf holds text, which is a view of it: a chunk is appended to buf in
	// amortized constant time instead of copying all the text so far. Bytes
	// are only ever written past the end of text, so every string text was
	// before stays as it was.
	buf []byte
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
	s.text = base.Own(s.buf)
	s.Bump()
}

// SetFinal marks the text finished, and then keeps it at its size: the
// room the buffer kept to grow in is not needed any more.
func (s *streamItem) SetFinal(value bool) {
	if value && cap(s.buf) > len(s.text)+len(s.text)/8 {
		s.text, s.buf = strings.Clone(s.text), nil
	}
	s.chatBase.SetFinal(value)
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
	// live renders the message while it streams, a block at a time.
	live liveMarkdown
}

func NewAssistantItem(c *Common, md *Markdown, model string) *AssistantItem {
	return &AssistantItem{streamItem: streamItem{chatBase: newBase(c, md, model)}}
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
		body := i.md.Render(text, max(w-markerCols, 1))
		if i.final {
			i.live = liveMarkdown{}
		}
		return hang(i.common.Styles.Base.Text.Render(assistantMarker), body)
	})
}

const (
	assistantMarker = "●"
	thinkingMarker  = "✻"
	markerCols      = 2
)

// hang puts marker in front of the first non-blank line and indents the rest
// under it, so a block reads as one unit beside its marker.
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
		return hang(i.common.Styles.Base.Dim.Render(thinkingMarker), style.Render(ansi.Wrap(strings.TrimRight(text, "\n"), max(w-markerCols, 1), "")))
	})
}

type BannerItem struct {
	chatBase
	text    string
	current string
	primary string
}

func NewBannerItem(c *Common, md *Markdown, text, model, primary string) *BannerItem {
	item := &BannerItem{chatBase: newBase(c, md, model), text: text, current: model, primary: primary}
	item.final = true
	return item
}

func (i *BannerItem) GroupRole() GroupRole {
	return RoleReset
}

func (i *BannerItem) Kind() string {
	return "banner"
}

func (i *BannerItem) Text() string {
	return i.text
}

func (i *BannerItem) SetModelContext(current, primary string) {
	if i.current == current && i.primary == primary {
		return
	}
	i.current = current
	i.primary = primary
	i.Bump()
}

func (i *BannerItem) Render(width int) string {
	return i.render(width, func(w int) string {
		text := i.text
		if i.current != "" && i.primary != "" && i.current != i.primary {
			text += " · " + ProviderModelLabel(i.current)
		}
		label := Fit(text+" ", w)
		fill := strings.Repeat("─", max(w-ansi.StringWidth(label), 0))
		return i.common.Styles.Base.Accent.Render(label + fill)
	})
}

type UserItem struct {
	chatBase
	text string
}

func NewUserItem(c *Common, md *Markdown, text string) *UserItem {
	item := &UserItem{chatBase: newBase(c, md, ""), text: text}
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

type PlanItem struct {
	chatBase
	entries []PlanEntry
}

func NewPlanItem(c *Common, md *Markdown, model string) *PlanItem {
	return &PlanItem{chatBase: newBase(c, md, model)}
}

func (i *PlanItem) GroupRole() GroupRole {
	return RoleMember
}

func (i *PlanItem) Kind() string {
	return "plan"
}

func (i *PlanItem) Plan() []PlanEntry {
	return i.entries
}

func (i *PlanItem) SetEntries(entries []PlanEntry) {
	i.entries = entries
	i.Bump()
}

func (i *PlanItem) Restore(entries []PlanEntry) *PlanItem {
	i.entries = append([]PlanEntry(nil), entries...)
	i.final = true
	i.Bump()
	return i
}

func (i *PlanItem) Render(width int) string {
	if len(i.entries) == 0 {
		return ""
	}
	return i.render(width, func(w int) string {
		st := i.common.Styles
		lines := make([]string, 0, len(i.entries))
		for _, entry := range i.entries {
			icon := st.Base.Dim.Render("○")
			text := st.Base.Muted.Render(entry.Content)
			switch entry.Status {
			case "completed":
				icon = st.Base.Success.Render("✓")
			case "in_progress":
				icon = st.Base.Warning.Render("◐")
				text = st.Base.Text.Render(entry.Content)
			}
			lines = append(lines, Hang(icon+" ", text, w))
		}
		return strings.Join(lines, "\n")
	})
}

type HeaderItem struct {
	chatBase
	text string
}

func NewHeaderItem(c *Common, md *Markdown, text string) *HeaderItem {
	item := &HeaderItem{chatBase: newBase(c, md, ""), text: text}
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
		return FitBlock(i.text, w)
	})
}

const (
	Gutter        = 1
	IndentCols    = 2
	BlockGap      = 1
	ColumnGap     = 2
	Ellipsis      = "…"
	DefaultWidth  = 80
	DefaultHeight = 24
	MinWidth      = 20

	CompactWidth      = 60
	ShortHeight       = 24
	LiveMinRows       = 3
	EditorMaxRows     = 10
	CompleterMaxRows  = 8
	DialogMaxWidth    = 100
	EditorPromptWidth = 2
)

type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type ToolContent struct {
	Type    string        `json:"type"`
	Content *ContentBlock `json:"content"`
	Path    string        `json:"path"`
	OldText *string       `json:"oldText"`
	NewText string        `json:"newText"`
}

type ToolLocation struct {
	Path string `json:"path"`
	Line *int   `json:"line"`
}

type ToolCall struct {
	ToolCallID string        `json:"toolCallId"`
	Title      string        `json:"title"`
	Name       string        `json:"name"`
	Kind       string        `json:"kind"`
	Status     string        `json:"status"`
	Content    []ToolContent `json:"content"`
	Locations  []ToolLocation
	RawInput   json.RawMessage `json:"rawInput"`
	RawOutput  json.RawMessage `json:"rawOutput"`
}

type PlanEntry struct {
	Content  string `json:"content"`
	Priority string `json:"priority"`
	Status   string `json:"status"`
}
