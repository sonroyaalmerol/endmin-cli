package tui

import (
	"reflect"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

const (
	minRevealRunes = 3
	revealDivisor  = 6
)

type Span struct {
	Index int
	Start int
	End   int
}

type cachedBlock struct {
	width   int
	version uint64
	rows    []string
}

type rowView struct {
	width int
	gap   int
	gen   uint64
	rows  []string
	spans []Span
	// blocks are the rows of each span's block, as blockRows gave them:
	// a block given again unchanged keeps its rows where they are.
	blocks [][]string
	valid  bool
}

// keptPrefix is the view cut after its first n spans, sharing its arrays:
// what is appended after overwrites the rest, which is not used again.
func (v rowView) keptPrefix(n int) ([]string, []Span, [][]string) {
	end := 0
	if n > 0 {
		end = v.spans[n-1].End
	}
	return v.rows[:end], v.spans[:n], v.blocks[:n]
}

// sameRows says whether a and b are the same rows, not only equal ones.
func sameRows(a, b []string) bool {
	return len(a) == len(b) && len(a) > 0 && &a[0] == &b[0]
}

type Chat struct {
	// seen is rowSpans's set of the items it laid out, kept to reuse.
	seen   map[ListItem]bool
	l      *List
	common *Common
	md     *Markdown
	now    time.Time
	gap    int
	blocks map[ListItem]cachedBlock
	view   rowView
}

func NewChat(c *Common) *Chat {
	return &Chat{l: NewList(), common: c, md: NewMarkdown(*c.Styles), gap: BlockGap, blocks: map[ListItem]cachedBlock{}}
}

func (c *Chat) SetGap(n int) {
	if n < 0 {
		n = 0
	}
	c.gap = n
}

func (c *Chat) Empty() bool {
	return c.l.Len() == 0
}

func (c *Chat) Len() int {
	return c.l.Len()
}

func (c *Chat) Items() []ListItem {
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
	c.blocks = map[ListItem]cachedBlock{}
	c.view = rowView{}
}

func (c *Chat) Last() ListItem {
	return c.l.Last()
}

func (c *Chat) Append(item ListItem) {
	if item == nil {
		return
	}
	c.finalizeOthers(item)
	c.l.Append(item)
}

func (c *Chat) finalizeOthers(keep ListItem) {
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
		animatable, ok := item.(Animatable)
		if !ok || !animatable.Spinning() {
			continue
		}
		animatable.Advance(now)
		animating = true
	}
	return animating || c.Backlog()
}

// SetQuiet stops or restarts the spinners of running blocks.
func (c *Chat) SetQuiet(quiet bool) { c.common.Quiet = quiet }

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

// ViewRows are the rows from top, at most height of them, shared with the
// transcript's own: they must not be changed, and are good until the next
// call.
func (c *Chat) ViewRows(width, top, height int) []string {
	rows, _, total := c.rowSpans(width)
	top = max(top, 0)
	end := min(top+max(height, 0), total)
	if top >= end {
		return nil
	}
	return rows[top:end]
}

func (c *Chat) RenderView(width, top, height int) (string, []Span, int) {
	rows, spans, total := c.rowSpans(width)
	if height <= 0 {
		return "", spans, total
	}
	if top < 0 {
		top = 0
	}
	end := min(top+height, total)
	if top >= end {
		return "", spans, total
	}
	return strings.Join(rows[top:end], "\n"), spans, total
}

func (c *Chat) rowSpans(width int) ([]string, []Span, int) {
	gen := c.transcriptGen()
	if c.view.valid && c.view.width == width && c.view.gap == c.gap && c.view.gen == gen {
		return c.view.rows, c.view.spans, len(c.view.rows)
	}
	inner := ContentWidth(width)
	// The rows of the blocks before the first that changed are kept where
	// they are: a frame while a reply streams lays out and copies only the
	// reply, however long the transcript is.
	prev := c.view
	keep := prev.valid && prev.width == width && prev.gap == c.gap
	matched := 0
	var rows []string
	var spans []Span
	var blocks [][]string
	if c.seen == nil {
		c.seen = make(map[ListItem]bool, c.l.Len())
	}
	seen := c.seen
	clear(seen)
	for index, item := range c.l.Items() {
		if blockCacheable(item) {
			seen[item] = true
		}
		block := c.blockRows(item, width, inner)
		if len(block) == 0 {
			continue
		}
		if keep {
			if matched < len(prev.spans) && prev.spans[matched].Index == index && sameRows(prev.blocks[matched], block) {
				matched++
				continue
			}
			keep = false
			rows, spans, blocks = prev.keptPrefix(matched)
		}
		if n := len(spans); n > 0 && !labels(c.l.Items()[spans[n-1].Index]) {
			for range c.gap {
				rows = append(rows, "")
			}
		}
		start := len(rows)
		rows = append(rows, block...)
		spans = append(spans, Span{Index: index, Start: start, End: len(rows)})
		blocks = append(blocks, block)
	}
	if keep {
		rows, spans, blocks = prev.keptPrefix(matched)
	}
	for item := range c.blocks {
		if !seen[item] {
			delete(c.blocks, item)
		}
	}
	c.view = rowView{width: width, gap: c.gap, gen: gen, rows: rows, spans: spans, blocks: blocks, valid: true}
	return rows, spans, len(rows)
}

func (c *Chat) transcriptGen() uint64 {
	h := uint64(c.l.Len())*0x9e3779b97f4a7c15 + 1469598103934665603
	for _, item := range c.l.Items() {
		h ^= item.Version() + 0x9e3779b97f4a7c15 + (h << 6) + (h >> 2)
	}
	return h
}

func (c *Chat) blockRows(item ListItem, width, inner int) []string {
	version := item.Version()
	cacheable := blockCacheable(item)
	cached, ok := cachedBlock{}, false
	if cacheable {
		cached, ok = c.blocks[item]
	}
	if ok && cached.width == width && cached.version == version {
		return cached.rows
	}
	if live, ok := item.(liveRower); ok {
		finish := func(block string) []string {
			return WrapRows(FitBlock(c.frameBlock(block, item, width), width), width)
		}
		if rows, ok := live.LiveRows(width, inner, finish); ok {
			return rows
		}
	}
	text := c.l.RenderItem(inner, item)
	if text == "" {
		return nil
	}
	text = FitBlock(c.frameBlock(text, item, width), width)
	rows := WrapRows(text, width)
	if cacheable {
		c.blocks[item] = cachedBlock{width: width, version: version, rows: rows}
		// A finished item is held once, as these rows, not also as its
		// rendered text.
		if releaser, ok := item.(renderReleaser); ok && ready(item) {
			releaser.releaseRender()
		}
	}
	return rows
}

// renderReleaser is an item that can drop the render it keeps.
type renderReleaser interface{ releaseRender() }

// liveRower is an item that lays out its rows itself while it streams, so
// that a frame does not lay out what has not changed.
type liveRower interface {
	LiveRows(width, inner int, finish func(block string) []string) ([]string, bool)
}

func blockCacheable(item ListItem) bool {
	if item == nil {
		return false
	}
	return reflect.TypeOf(item).Comparable()
}

func ready(item ListItem) bool {
	if final, ok := item.(Finalizable); ok && !final.Final() {
		return false
	}
	if revealer, ok := item.(Revealer); ok && !revealer.Revealed() {
		return false
	}
	return true
}

func (c *Chat) frameBlock(text string, item ListItem, width int) string {
	if paneled, ok := item.(Paneled); ok {
		return FillBlock(Indent(text, Gutter), paneled.Panel(), width)
	}
	return Indent(text, Gutter)
}

// Drop takes a part out.
func (c *Chat) Drop(id string) {
	for n, item := range c.l.Items() {
		if named, ok := item.(interface{ ID() string }); ok && named.ID() == id {
			c.l.DropRange(n, 1)
			c.view.valid = false
			return
		}
	}
}

// labels says whether an item belongs to the one after it, such as the name
// of the model that says it.
func labels(item ListItem) bool {
	node, ok := item.(*NodeItem)
	return ok && node.node.Class == view.Label
}
