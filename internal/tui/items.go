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
	// live renders the message while it streams, a paragraph at a time.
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
		inner := max(w-markerCols, 1)
		var body string
		if i.final {
			body = i.md.Render(text, inner)
			i.live = liveMarkdown{}
		} else {
			body = i.live.render(i.md, text, inner)
		}
		return hang(i.common.Styles.Base.Text.Render(assistantMarker), body)
	})
}

// liveMarkdown renders markdown that grows at its end, as a message does
// while it streams: each paragraph that is complete is rendered once and
// kept, so a frame renders only the paragraph still growing, whatever the
// length of the message. The whole message is rendered again, once, when it
// is final, as paragraphs rendered apart can differ slightly at their joins.
type liveMarkdown struct {
	width int
	// end is how much of the text the kept paragraphs cover; it is always
	// at the start of a paragraph outside a code fence.
	end   int
	parts []string
	// ends are where each part ends in the text.
	ends []int
	// rows are the screen rows of the parts, laid out by the last finish
	// the transcript gave, for the width it gave it.
	rows      [][]string
	rowsWidth int
}

// LiveRows are the screen rows of a message that is still streaming: the
// rows of each finished paragraph are made once and kept, and only the
// paragraph still growing is laid out again. finish lays a block out in
// rows, line by line, as the transcript does with every block. False when
// the message is final, which the transcript lays out whole, once.
func (i *AssistantItem) LiveRows(width, inner int, finish func(block string) []string) ([]string, bool) {
	text := i.visible()
	if i.final || text == "" {
		return nil, false
	}
	l := &i.live
	l.sync(i.md, text, max(inner-markerCols, 1))
	if l.rowsWidth != width || len(l.rows) > len(l.parts) {
		l.rows, l.rowsWidth = nil, width
	}
	marker := i.common.Styles.Base.Text.Render(assistantMarker)
	block := func(n int, part string) string {
		if n == 0 {
			return hang(marker, part)
		}
		return Indent(part, markerCols)
	}
	for n := len(l.rows); n < len(l.parts); n++ {
		l.rows = append(l.rows, finish(block(n, l.parts[n])))
	}
	var tail []string
	if rendered := i.md.Render(text[l.end:], max(inner-markerCols, 1)); rendered != "" {
		tail = finish(block(len(l.parts), rendered))
	}
	size := len(tail)
	for _, rows := range l.rows {
		size += len(rows)
	}
	out := make([]string, 0, size)
	for _, rows := range l.rows {
		out = append(out, rows...)
	}
	return append(out, tail...), true
}

// sync renders the paragraphs of text that are complete and not kept yet.
func (l *liveMarkdown) sync(md *Markdown, text string, width int) {
	if l.width != width {
		*l = liveMarkdown{width: width}
	}
	for len(l.ends) > 0 && l.ends[len(l.ends)-1] > len(text) {
		l.parts, l.ends = l.parts[:len(l.parts)-1], l.ends[:len(l.ends)-1]
		if len(l.rows) > len(l.parts) {
			l.rows = l.rows[:len(l.parts)]
		}
		l.end = 0
		if n := len(l.ends); n > 0 {
			l.end = l.ends[n-1]
		}
	}
	for {
		next := paragraphBoundary(text[l.end:], 1)
		if next < 0 || l.end+next >= len(text) {
			return
		}
		l.end += next
		if part := md.Render(text[l.end-next:l.end], width); part != "" {
			l.parts = append(l.parts, part)
			l.ends = append(l.ends, l.end)
		}
	}
}

func (l *liveMarkdown) render(md *Markdown, text string, width int) string {
	if l.width != width {
		*l = liveMarkdown{width: width}
	}
	// A shorter text drops only the parts past its end.
	for len(l.ends) > 0 && l.ends[len(l.ends)-1] > len(text) {
		l.parts, l.ends = l.parts[:len(l.parts)-1], l.ends[:len(l.ends)-1]
		l.end = 0
		if n := len(l.ends); n > 0 {
			l.end = l.ends[n-1]
		}
	}
	for {
		next := paragraphBoundary(text[l.end:], 1)
		if next < 0 || l.end+next >= len(text) {
			break
		}
		l.end += next
		if part := md.Render(text[l.end-next:l.end], width); part != "" {
			l.parts = append(l.parts, part)
			l.ends = append(l.ends, l.end)
		}
	}
	tail := md.Render(text[l.end:], width)
	if len(l.parts) == 0 {
		return tail
	}
	if tail == "" {
		return strings.Join(l.parts, "\n")
	}
	// The tail takes the spare slot after the kept parts, if there is one:
	// the parts themselves do not change.
	return strings.Join(append(l.parts, tail), "\n")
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
