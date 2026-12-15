package tui

import (
	"fmt"
	"sync/atomic"

	"charm.land/lipgloss/v2"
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
