package list

import (
	"reflect"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

type Item interface {
	Render(width int) string
	Version() uint64
}

type Versioned struct {
	version uint64
}

func (v *Versioned) Version() uint64 {
	return v.version
}

func (v *Versioned) Bump() {
	v.version++
}

type Identifiable interface {
	ID() string
}

type Finalizable interface {
	Final() bool
}

type Animatable interface {
	Spinning() bool
	Advance(now time.Time)
}

type Expandable interface {
	SetExpanded(bool)
}

type cell struct {
	width   int
	version uint64
	text    string
}

type List struct {
	items []Item
	index map[string]int
	memo  map[Item]cell
	gap   int
}

func New() *List {
	return &List{index: map[string]int{}, memo: map[Item]cell{}, gap: styles.BlockGap}
}

func (l *List) SetGap(n int) {
	if n < 0 {
		n = 0
	}
	l.gap = n
}

func (l *List) Prepend(item Item) {
	if item == nil {
		return
	}
	l.items = append([]Item{item}, l.items...)
	l.rebuildIndex()
}

func (l *List) Append(item Item) {
	if item == nil {
		return
	}
	l.items = append(l.items, item)
	if id, ok := item.(Identifiable); ok && id.ID() != "" {
		l.ensureIndex()[id.ID()] = len(l.items) - 1
	}
}

func (l *List) Upsert(id string, build func() Item) Item {
	if id != "" {
		if existing, ok := l.Get(id); ok {
			position := l.index[id]
			l.dropMemo(existing)
			item := build()
			l.items[position] = item
			l.index[id] = position
			return item
		}
	}
	item := build()
	l.Append(item)
	return item
}

func (l *List) Get(id string) (Item, bool) {
	if id == "" {
		return nil, false
	}
	position, ok := l.index[id]
	if !ok || position < 0 || position >= len(l.items) {
		return nil, false
	}
	return l.items[position], true
}

func (l *List) Items() []Item {
	return append([]Item(nil), l.items...)
}

func (l *List) Len() int {
	return len(l.items)
}

func (l *List) Last() Item {
	if len(l.items) == 0 {
		return nil
	}
	return l.items[len(l.items)-1]
}

func (l *List) DropPrefix(n int) []Item {
	if n <= 0 {
		return nil
	}
	if n > len(l.items) {
		n = len(l.items)
	}
	dropped := append([]Item(nil), l.items[:n]...)
	for _, item := range dropped {
		l.dropMemo(item)
	}
	l.items = append([]Item(nil), l.items[n:]...)
	l.rebuildIndex()
	return dropped
}

// DropRange removes up to n items starting at start and returns them. The
// bounds are clamped to the list, memoized cells for the removed items are
// evicted and the identifier index is rebuilt.
func (l *List) DropRange(start, n int) []Item {
	if n <= 0 {
		return nil
	}
	if start < 0 {
		start = 0
	}
	if start > len(l.items) {
		start = len(l.items)
	}
	if start+n > len(l.items) {
		n = len(l.items) - start
	}
	if n <= 0 {
		return nil
	}
	dropped := append([]Item(nil), l.items[start:start+n]...)
	for _, item := range dropped {
		l.dropMemo(item)
	}
	l.items = append(append([]Item(nil), l.items[:start]...), l.items[start+n:]...)
	l.rebuildIndex()
	return dropped
}

func (l *List) Truncate(n int) {
	if n < 0 {
		n = 0
	}
	if n >= len(l.items) {
		return
	}
	for _, item := range l.items[n:] {
		l.dropMemo(item)
	}
	l.items = append([]Item(nil), l.items[:n]...)
	l.rebuildIndex()
}

func (l *List) Clear() {
	l.items = nil
	l.index = map[string]int{}
	l.memo = map[Item]cell{}
}

func (l *List) Render(width int) string {
	parts := make([]string, 0, len(l.items))
	for _, item := range l.items {
		text := l.RenderItem(width, item)
		if text == "" {
			continue
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, strings.Repeat("\n", l.gap+1))
}

func (l *List) RenderItem(width int, item Item) string {
	if item == nil {
		return ""
	}
	width = common.WidthOr(width)
	if !cacheable(item) {
		return item.Render(width)
	}
	if cached, ok := l.memo[item]; ok && cached.width == width && cached.version == item.Version() {
		return cached.text
	}
	text := item.Render(width)
	l.ensureMemo()[item] = cell{width: width, version: item.Version(), text: text}
	return text
}

func (l *List) ensureIndex() map[string]int {
	if l.index == nil {
		l.index = map[string]int{}
	}
	return l.index
}

func (l *List) ensureMemo() map[Item]cell {
	if l.memo == nil {
		l.memo = map[Item]cell{}
	}
	return l.memo
}

func (l *List) dropMemo(item Item) {
	if l.memo == nil || !cacheable(item) {
		return
	}
	delete(l.memo, item)
}

func (l *List) rebuildIndex() {
	l.index = map[string]int{}
	for position, item := range l.items {
		if id, ok := item.(Identifiable); ok && id.ID() != "" {
			l.index[id.ID()] = position
		}
	}
}

func cacheable(item Item) bool {
	if item == nil {
		return false
	}
	kind := reflect.TypeOf(item)
	return kind.Comparable()
}
