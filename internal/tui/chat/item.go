package chat

import (
	"fmt"
	"sync/atomic"

	"charm.land/lipgloss/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/list"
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
	list.Finalizable
	SetFinal(bool)
	CanFinalize() bool
}

type hiddenSetter interface {
	SetHidden(bool)
}

type Paneled interface {
	Panel() lipgloss.Style
}

var itemSeq uint64

func newID() string {
	return fmt.Sprintf("chat-%d", atomic.AddUint64(&itemSeq, 1))
}

type cachedRender struct {
	width   int
	version uint64
	text    string
	valid   bool
}

func (c *cachedRender) render(width int, version uint64, build func(int) string) string {
	width = common.WidthOr(width)
	if c.valid && c.width == width && c.version == version {
		return c.text
	}
	c.text = build(width)
	c.width = width
	c.version = version
	c.valid = true
	return c.text
}

type base struct {
	*list.Versioned
	common *common.Common
	md     *common.Markdown
	id     string
	model  string
	final  bool
	cache  cachedRender
}

func newBase(c *common.Common, md *common.Markdown, model string) base {
	return base{Versioned: &list.Versioned{}, common: c, md: md, id: newID(), model: model}
}

func (b *base) ID() string {
	return b.id
}

func (b *base) Model() string {
	return b.model
}

func (b *base) Final() bool {
	return b.final
}

func (b *base) SetFinal(value bool) {
	if b.final == value {
		return
	}
	b.final = value
	b.Bump()
}

func (b *base) CanFinalize() bool {
	return true
}

func (b *base) render(width int, build func(int) string) string {
	return b.cache.render(width, b.Version(), build)
}
