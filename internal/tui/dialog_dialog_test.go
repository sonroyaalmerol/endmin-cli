package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

var (
	_ Dialog = (*Selector)(nil)
	_ Dialog = (*Ask)(nil)
	_ Dialog = (*Prompt)(nil)
)

type stubDialog struct {
	id     string
	action DialogAction
	text   string
}

func (s *stubDialog) ID() string {
	return s.id
}

func (s *stubDialog) HandleMsg(tea.Msg) DialogAction {
	return s.action
}

func (s *stubDialog) Render(width int) string {
	return s.text
}

func TestOverlayPushPopAndRouting(t *testing.T) {
	var o Overlay
	if o.Top() != nil || o.Len() != 0 {
		t.Fatal("an empty overlay has a top")
	}
	first := &stubDialog{id: "first", action: ActionNone{}, text: "first"}
	second := &stubDialog{id: "second", action: ActionClose{}, text: "second"}
	o.Push(first)
	o.Push(second)
	if o.Len() != 2 || o.Top() != second || !o.Contains("first") || o.Contains("missing") {
		t.Fatalf("overlay = %#v", o)
	}
	if got := o.Render(80); got != "second" {
		t.Fatalf("render = %q", got)
	}
	if _, ok := o.HandleMsg(nil).(ActionClose); !ok {
		t.Fatal("routing did not reach the top dialog")
	}
	if o.Len() != 1 || o.Top() != first {
		t.Fatalf("close did not pop the top: len = %d", o.Len())
	}
	if o.Pop() != first || o.Len() != 0 || o.Pop() != nil {
		t.Fatal("pop did not unwind the stack")
	}
}

func TestOverlayClear(t *testing.T) {
	o := &Overlay{}
	o.Push(&stubDialog{id: "a", action: ActionNone{}})
	o.Push(&stubDialog{id: "b", action: ActionNone{}})
	o.Clear()
	if o.Len() != 0 || o.Top() != nil {
		t.Fatalf("len = %d", o.Len())
	}
}

func TestAskValidationAndAnswer(t *testing.T) {
	st := testStyles()
	a := NewAsk(st, "ask", "Value", false)
	a.Value = func() string { return "bad" }
	a.Validate = func(value string) error {
		if value != "good" {
			return errValue
		}
		return nil
	}
	if _, ok := a.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}).(ActionNone); !ok {
		t.Fatal("invalid input should not answer")
	}
	if a.Err() != "bad value" {
		t.Fatalf("err = %q", a.Err())
	}
	a.Value = func() string { return "good" }
	action, ok := a.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}).(ActionAnswer)
	if !ok || action.Value != "good" || action.Cancel {
		t.Fatalf("action = %#v", action)
	}
	action, ok = a.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEscape}).(ActionAnswer)
	if !ok || !action.Cancel {
		t.Fatalf("cancel = %#v", action)
	}
}

var errValue = &valueError{}

type valueError struct{}

func (*valueError) Error() string {
	return "bad value"
}

func TestPromptAnswer(t *testing.T) {
	p := NewPrompt(testStyles(), "ui:1", "Edit")
	p.Value = func() string { return "draft" }
	action, ok := p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}).(ActionAnswer)
	if !ok || action.Value != "draft" {
		t.Fatalf("action = %#v", action)
	}
	view := stripped(p.Render(80))
	if !strings.Contains(view, "Edit") {
		t.Fatalf("view = %q", view)
	}
}

func TestOverlayRemove(t *testing.T) {
	var o Overlay
	first := &stubDialog{id: "first", action: ActionNone{}}
	second := &stubDialog{id: "second", action: ActionNone{}}
	third := &stubDialog{id: "third", action: ActionNone{}}
	o.Push(first)
	o.Push(second)
	o.Push(third)
	if o.Remove("missing") != nil {
		t.Fatal("removed a dialog that was not there")
	}
	if got := o.Remove("second"); got != second {
		t.Fatalf("removed = %#v", got)
	}
	if o.Len() != 2 || o.At(0) != first || o.At(1) != third {
		t.Fatalf("stack = %#v", o)
	}
	if o.Remove("third") != third || o.Top() != first || o.Len() != 1 {
		t.Fatal("remove did not keep the remaining stack")
	}
	if o.Remove("first") != first || o.Len() != 0 || o.Top() != nil {
		t.Fatal("remove did not empty the stack")
	}
}
