package dialog

import (
	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
)

type Action interface {
	action()
}

type ActionNone struct{}

type ActionClose struct{}

type ActionCmd struct {
	Cmd tea.Cmd
}

type ActionSelect struct {
	Kind  string
	Value string
	Index int
}

type ActionAnswer struct {
	ID     string
	Value  string
	Cancel bool
}

func (ActionNone) action()   {}
func (ActionClose) action()  {}
func (ActionCmd) action()    {}
func (ActionSelect) action() {}
func (ActionAnswer) action() {}

type Dialog interface {
	ID() string
	HandleMsg(tea.Msg) Action
	Render(width int) string
}

type Overlay struct {
	stack []Dialog
}

func (o *Overlay) Push(d Dialog) {
	if d == nil {
		return
	}
	o.stack = append(o.stack, d)
}

func (o *Overlay) Pop() Dialog {
	if len(o.stack) == 0 {
		return nil
	}
	last := len(o.stack) - 1
	d := o.stack[last]
	o.stack[last] = nil
	o.stack = o.stack[:last]
	return d
}

func (o *Overlay) Remove(id string) Dialog {
	for i := len(o.stack) - 1; i >= 0; i-- {
		if o.stack[i].ID() != id {
			continue
		}
		d := o.stack[i]
		copy(o.stack[i:], o.stack[i+1:])
		last := len(o.stack) - 1
		o.stack[last] = nil
		o.stack = o.stack[:last]
		return d
	}
	return nil
}

func (o *Overlay) Top() Dialog {
	if len(o.stack) == 0 {
		return nil
	}
	return o.stack[len(o.stack)-1]
}

func (o *Overlay) Get(id string) Dialog {
	for i := len(o.stack) - 1; i >= 0; i-- {
		if o.stack[i].ID() == id {
			return o.stack[i]
		}
	}
	return nil
}

func (o *Overlay) Contains(id string) bool {
	return o.Get(id) != nil
}

func (o *Overlay) Len() int {
	return len(o.stack)
}

func (o *Overlay) Clear() {
	o.stack = nil
}

func (o *Overlay) HandleMsg(msg tea.Msg) Action {
	top := o.Top()
	if top == nil {
		return ActionNone{}
	}
	action := top.HandleMsg(msg)
	if _, ok := action.(ActionClose); ok {
		o.Pop()
	}
	return action
}

func (o *Overlay) Render(width int) string {
	top := o.Top()
	if top == nil {
		return ""
	}
	return common.FitBlock(top.Render(width), common.WidthOr(width))
}

func (o *Overlay) At(index int) Dialog {
	if index < 0 || index >= len(o.stack) {
		return nil
	}
	return o.stack[index]
}
