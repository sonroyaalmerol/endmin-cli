package chat

import (
	"reflect"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/list"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

const (
	liveRenderBytes = 8 * 1024
	liveTailBytes   = 4 * 1024
	minRevealRunes  = 3
	revealDivisor   = 6
)

type labelState struct {
	model string
	role  GroupRole
	has   bool
}

type Span struct {
	Index int
	Start int
	End   int
}

type cachedBlock struct {
	width   int
	version uint64
	label   string
	rows    []string
}

type rowView struct {
	width   int
	primary string
	driver  string
	gap     int
	gen     uint64
	rows    []string
	spans   []Span
	valid   bool
}

type Chat struct {
	l            *list.List
	common       *common.Common
	md           *common.Markdown
	current      string
	primary      string
	driver       string
	expand       bool
	hideThink    bool
	now          time.Time
	gap          int
	settled      int
	rendered     int
	settledState labelState
	header       *HeaderItem
	blocks       map[list.Item]cachedBlock
	view         rowView
}

func New(c *common.Common) *Chat {
	return &Chat{l: list.New(), common: c, md: common.NewMarkdown(*c.Styles), gap: styles.BlockGap, blocks: map[list.Item]cachedBlock{}}
}

func (c *Chat) SetGap(n int) {
	if n < 0 {
		n = 0
	}
	c.gap = n
}

func (c *Chat) SetOptions(expandTools, hideThinking bool) {
	c.expand = expandTools
	c.hideThink = hideThinking
	for _, item := range c.l.Items() {
		if expandable, ok := item.(list.Expandable); ok {
			expandable.SetExpanded(expandTools)
		}
		if hidden, ok := item.(hiddenSetter); ok {
			hidden.SetHidden(hideThinking)
		}
		if bump, ok := item.(interface{ Bump() }); ok {
			bump.Bump()
		}
	}
}

func (c *Chat) SetModelContext(current, primary, driver string) {
	c.current = current
	c.primary = primary
	c.driver = driver
	items := c.l.Items()
	for i := len(items) - 1; i >= 0; i-- {
		if banner, ok := items[i].(*BannerItem); ok {
			banner.SetModelContext(current, primary, driver)
			break
		}
	}
}

func (c *Chat) SetNow(now time.Time) {
	c.now = now
	for _, item := range c.l.Items() {
		if animatable, ok := item.(list.Animatable); ok {
			animatable.Advance(now)
		}
	}
}

func (c *Chat) Now() time.Time {
	return c.now
}

func (c *Chat) Options() (expandTools, hideThinking bool) {
	return c.expand, c.hideThink
}

func (c *Chat) Empty() bool {
	return c.l.Len() == 0
}

func (c *Chat) Len() int {
	return c.l.Len()
}

func (c *Chat) Items() []list.Item {
	return c.l.Items()
}

func (c *Chat) Toggle(index int) bool {
	items := c.l.Items()
	if index < 0 || index >= len(items) {
		return false
	}
	toggleable, ok := items[index].(interface{ Toggle() bool })
	if !ok {
		return false
	}
	return toggleable.Toggle()
}

func (c *Chat) Clear() {
	c.l.Clear()
	c.settled = 0
	c.rendered = 0
	c.settledState = labelState{}
	c.header = nil
	c.blocks = map[list.Item]cachedBlock{}
	c.view = rowView{}
}

// Trim evicts the oldest settled and rendered blocks so that at most limit
// non-header items stay in the transcript. The header and any live
// (unsettled or unrendered) items are kept. It returns the number of blocks
// that were dropped.
func (c *Chat) Trim(limit int) int {
	if limit <= 0 {
		return 0
	}
	items := c.l.Items()
	start := 0
	if c.header != nil && len(items) > 0 && items[0] == c.header {
		start = 1
	}
	excess := len(items) - start - limit
	if excess <= 0 {
		return 0
	}
	settledLimit := min(c.settled, c.rendered)
	settledLimit = min(max(settledLimit, start), len(items))
	maxDrop := settledLimit - start
	if maxDrop <= 0 {
		return 0
	}
	drop := min(excess, maxDrop)
	if drop <= 0 {
		return 0
	}
	dropped := c.l.DropRange(start, drop)
	if len(dropped) == 0 {
		return 0
	}
	c.settled -= len(dropped)
	c.rendered -= len(dropped)
	if c.settled < 0 {
		c.settled = 0
	}
	if c.rendered < 0 {
		c.rendered = 0
	}
	for _, item := range dropped {
		if blockCacheable(item) {
			delete(c.blocks, item)
		}
	}
	c.view.valid = false
	return len(dropped)
}

func (c *Chat) Restore(items []list.Item) {
	for _, item := range items {
		c.l.Append(item)
	}
	c.settled = c.l.Len()
	c.rendered = c.settled
}

func (c *Chat) SetHeader(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	if c.header != nil {
		c.header.SetText(text)
		return
	}
	shift := c.l.Len() > 0
	c.header = NewHeaderItem(c.common, c.md, text)
	c.l.Prepend(c.header)
	if shift {
		c.settled++
		c.rendered++
	}
}

func (c *Chat) Last() list.Item {
	return c.l.Last()
}

func (c *Chat) Append(item list.Item) {
	if item == nil {
		return
	}
	c.finalizeOthers(item)
	c.l.Append(item)
}

func (c *Chat) PushUser(text string) {
	c.finalizeOthers(nil)
	c.l.Append(NewUserItem(c.common, c.md, text))
}

func (c *Chat) PushNotice(level, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	c.finalizeOthers(nil)
	c.l.Append(NewNoticeItem(c.common, c.md, level, text, ""))
}

func (c *Chat) PushNote(text, rendered string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	c.finalizeOthers(nil)
	c.l.Append(NewNoticeItem(c.common, c.md, "", text, rendered))
}

func (c *Chat) PushBanner(name string) {
	if strings.TrimSpace(name) == "" {
		return
	}
	c.finalizeOthers(nil)
	c.l.Append(NewBannerItem(c.common, c.md, "── Stage: "+name, c.current, c.primary, c.driver))
}

func (c *Chat) PushAssistant(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	c.finalizeOthers(nil)
	c.l.Append(NewAssistantItem(c.common, c.md, c.current).Restore(text))
}

func (c *Chat) AppendAssistant(text string) {
	if text == "" {
		return
	}
	if last, ok := c.l.Last().(*AssistantItem); ok && !last.Final() {
		last.Append(text)
		return
	}
	item := NewAssistantItem(c.common, c.md, c.current)
	item.Append(text)
	c.Append(item)
}

func (c *Chat) AppendThinking(text string) {
	if text == "" {
		return
	}
	if last, ok := c.l.Last().(*ThinkingItem); ok && !last.Final() {
		last.Append(text)
		return
	}
	item := NewThinkingItem(c.common, c.md, c.current)
	item.SetHidden(c.hideThink)
	item.Append(text)
	c.Append(item)
}

func (c *Chat) ApplyTool(call ToolCall, at time.Time) {
	at = eventTime(at)
	if call.ToolCallID != "" {
		items := c.l.Items()
		for i := len(items) - 1; i >= 0; i-- {
			item, ok := items[i].(*ToolItem)
			if !ok || item.call.ToolCallID != call.ToolCallID {
				continue
			}
			item.Merge(call)
			item.Stamp(at)
			return
		}
	}
	if item := c.latestTool(call.ToolCallID != ""); item != nil {
		item.Merge(call)
		item.Stamp(at)
		return
	}
	item := NewToolItem(c.common, c.md, c.current, call, c.expand, c.now)
	item.Stamp(at)
	c.Append(item)
}

func (c *Chat) latestTool(requireEmptyID bool) *ToolItem {
	items := c.l.Items()
	for i := len(items) - 1; i >= 0; i-- {
		item, ok := items[i].(*ToolItem)
		if !ok || item.Final() {
			continue
		}
		if requireEmptyID && item.call.ToolCallID != "" {
			continue
		}
		return item
	}
	return nil
}

func eventTime(at time.Time) time.Time {
	if at.IsZero() {
		return time.Now()
	}
	return at
}

func (c *Chat) ApplyPlan(entries []PlanEntry) {
	items := c.l.Items()
	for i := len(items) - 1; i >= 0; i-- {
		item, ok := items[i].(*PlanItem)
		if !ok || item.Final() {
			continue
		}
		item.SetEntries(entries)
		return
	}
	item := NewPlanItem(c.common, c.md, c.current)
	item.SetEntries(entries)
	c.Append(item)
}

func (c *Chat) finalizeOthers(keep list.Item) {
	for _, item := range c.l.Items() {
		if keep != nil && item == keep {
			continue
		}
		final, ok := item.(Finalizable)
		if !ok || final.Final() || !final.CanFinalize() {
			continue
		}
		final.SetFinal(true)
	}
}

func (c *Chat) RevealAll() {
	for _, item := range c.l.Items() {
		if revealer, ok := item.(Revealer); ok {
			revealer.RevealAll()
		}
	}
}

func (c *Chat) Backlog() bool {
	for _, item := range c.l.Items() {
		if revealer, ok := item.(Revealer); ok && !revealer.Revealed() {
			return true
		}
	}
	return false
}

func (c *Chat) Tick() bool {
	for _, item := range c.l.Items() {
		if revealer, ok := item.(Revealer); ok && !revealer.Revealed() {
			revealer.RevealTick()
		}
	}
	return c.Backlog()
}

func (c *Chat) Advance(now time.Time) bool {
	c.now = now
	animating := false
	for _, item := range c.l.Items() {
		animatable, ok := item.(list.Animatable)
		if !ok || !animatable.Spinning() {
			continue
		}
		animatable.Advance(now)
		animating = true
	}
	return animating || c.Backlog()
}

func (c *Chat) FinishTurn() {
	for _, item := range c.l.Items() {
		if revealer, ok := item.(Revealer); ok && !revealer.Revealed() {
			revealer.RevealAll()
		}
		final, ok := item.(Finalizable)
		if !ok || final.Final() || !final.CanFinalize() {
			continue
		}
		final.SetFinal(true)
	}
}

func (c *Chat) Render(width int) string {
	rows, _, _ := c.rowSpans(width)
	return strings.Join(rows, "\n")
}

func (c *Chat) RenderAll(width int) string {
	return c.Render(width)
}

func (c *Chat) RenderLive(width, budget int) string {
	text := c.Render(width)
	if text == "" {
		return ""
	}
	if budget < styles.LiveMinRows {
		budget = styles.LiveMinRows
	}
	lines := common.WrapRows(text, width)
	if len(lines) > budget {
		lines = lines[len(lines)-budget:]
	}
	return strings.Join(lines, "\n")
}

func (c *Chat) Settle() []list.Item {
	items := c.l.Items()
	count := c.settled
	for count < len(items) && ready(items[count]) {
		count++
	}
	if count <= c.settled {
		return nil
	}
	out := append([]list.Item(nil), items[c.settled:count]...)
	c.settled = count
	return out
}

func (c *Chat) SettleAll() []list.Item {
	c.RevealAll()
	for _, item := range c.l.Items() {
		if final, ok := item.(Finalizable); ok && !final.Final() {
			final.SetFinal(true)
		}
	}
	items := c.l.Items()
	if c.settled >= len(items) {
		return nil
	}
	out := append([]list.Item(nil), items[c.settled:]...)
	c.settled = len(items)
	return out
}

func (c *Chat) RenderSettled(width int) string {
	items := c.l.Items()
	if c.settled > len(items) {
		c.settled = len(items)
	}
	if c.rendered > c.settled {
		c.rendered = c.settled
	}
	visible := make([]list.Item, 0, c.settled-c.rendered)
	for _, item := range items[c.rendered:c.settled] {
		if _, ok := item.(*HeaderItem); ok {
			continue
		}
		visible = append(visible, item)
	}
	text, state := c.renderSequence(visible, width, c.settledState)
	c.settledState = state
	c.rendered = c.settled
	return text
}

func (c *Chat) RenderItems(items []list.Item, width int) string {
	text, _ := c.renderSequence(items, width, labelState{})
	return text
}

func (c *Chat) RenderView(width, top, height int) (string, []Span, int) {
	rows, spans, total := c.rowSpans(width)
	if height <= 0 {
		return "", spans, total
	}
	if top < 0 {
		top = 0
	}
	end := top + height
	if end > total {
		end = total
	}
	if top >= end {
		return "", spans, total
	}
	return strings.Join(rows[top:end], "\n"), spans, total
}

func (c *Chat) rowSpans(width int) ([]string, []Span, int) {
	gen := c.transcriptGen()
	if c.view.valid && c.view.width == width && c.view.primary == c.primary && c.view.driver == c.driver && c.view.gap == c.gap && c.view.gen == gen {
		return c.view.rows, c.view.spans, len(c.view.rows)
	}
	inner := common.ContentWidth(width)
	rows := make([]string, 0, 16)
	spans := make([]Span, 0, c.l.Len())
	seen := make(map[list.Item]bool, c.l.Len())
	state := labelState{}
	for index, item := range c.l.Items() {
		if blockCacheable(item) {
			seen[item] = true
		}
		label, next := c.labelFor(item, state)
		state = next
		block := c.blockRows(item, width, inner, label)
		if len(block) == 0 {
			continue
		}
		if len(rows) > 0 {
			for i := 0; i < c.gap; i++ {
				rows = append(rows, "")
			}
		}
		start := len(rows)
		rows = append(rows, block...)
		spans = append(spans, Span{Index: index, Start: start, End: len(rows)})
	}
	for item := range c.blocks {
		if !seen[item] {
			delete(c.blocks, item)
		}
	}
	c.view = rowView{width: width, primary: c.primary, driver: c.driver, gap: c.gap, gen: gen, rows: rows, spans: spans, valid: true}
	return rows, spans, len(rows)
}

func (c *Chat) transcriptGen() uint64 {
	h := uint64(c.l.Len())*0x9e3779b97f4a7c15 + 1469598103934665603
	for _, item := range c.l.Items() {
		h ^= item.Version() + 0x9e3779b97f4a7c15 + (h << 6) + (h >> 2)
	}
	return h
}

func (c *Chat) blockRows(item list.Item, width, inner int, label string) []string {
	version := item.Version()
	cacheable := blockCacheable(item)
	cached, ok := cachedBlock{}, false
	if cacheable {
		cached, ok = c.blocks[item]
	}
	if ok && cached.width == width && cached.version == version && cached.label == label {
		return cached.rows
	}
	text := c.l.RenderItem(inner, item)
	if text == "" {
		return nil
	}
	if label != "" {
		text = common.Fit(label, inner) + "\n" + text
	}
	text = common.FitBlock(c.frameBlock(text, item, width), width)
	rows := common.WrapRows(text, width)
	if cacheable {
		c.blocks[item] = cachedBlock{width: width, version: version, label: label, rows: rows}
	}
	return rows
}

func blockCacheable(item list.Item) bool {
	if item == nil {
		return false
	}
	return reflect.TypeOf(item).Comparable()
}

func ready(item list.Item) bool {
	if final, ok := item.(Finalizable); ok && !final.Final() {
		return false
	}
	if revealer, ok := item.(Revealer); ok && !revealer.Revealed() {
		return false
	}
	return true
}

func (c *Chat) renderSequence(items []list.Item, width int, state labelState) (string, labelState) {
	inner := common.ContentWidth(width)
	rendered := make([]string, 0, len(items))
	for _, item := range items {
		label, next := c.labelFor(item, state)
		state = next
		text := c.l.RenderItem(inner, item)
		if text == "" {
			continue
		}
		if label != "" {
			text = common.Fit(label, inner) + "\n" + text
		}
		rendered = append(rendered, c.frameBlock(text, item, width))
	}
	return strings.Join(rendered, strings.Repeat("\n", c.gap+1)), state
}

func (c *Chat) frameBlock(text string, item list.Item, width int) string {
	if paneled, ok := item.(Paneled); ok {
		return common.FillBlock(common.Indent(text, styles.Gutter), paneled.Panel(), width)
	}
	return common.Indent(text, styles.Gutter)
}

func (c *Chat) labelFor(item list.Item, state labelState) (string, labelState) {
	role := RoleNeutral
	if grouped, ok := item.(Grouped); ok {
		role = grouped.GroupRole()
	}
	switch role {
	case RoleReset:
		state.model = ""
		state.role = role
		state.has = true
		return "", state
	case RoleNeutral:
		state.role = role
		state.has = true
		return "", state
	}
	model := ""
	if modeled, ok := item.(Modeled); ok {
		model = modeled.Model()
	}
	if model == "" {
		state.role = role
		state.has = true
		return "", state
	}
	broken := !state.has || state.role == RoleReset || state.model != model
	label := ""
	if broken && c.primary != "" && model != c.primary {
		label = c.common.Styles.Base.Dim.Render("◆ " + common.ProviderModelLabel(model, c.driver))
	}
	state.model = model
	state.role = role
	state.has = true
	return label, state
}
