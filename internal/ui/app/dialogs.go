package app

import (
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// DialogItem is an option of a Selector.
type DialogItem struct {
	ID      string
	Label   string
	Detail  string
	Value   string
	Tag     string
	Current bool
	Doc     string
	Search  string
	Group   string
}

func DialogItemsFromStrings(values []string) []DialogItem {
	items := make([]DialogItem, 0, len(values))
	for _, value := range values {
		items = append(items, DialogItem{ID: value, Label: value})
	}
	return items
}

// Dialog is a question on the screen.
type Dialog interface {
	ID() string
	node() view.Node
}

// Overlay is a stack of dialogs, of which the top one shows.
type Overlay struct {
	stack []Dialog
	seq   int
}

func (o *Overlay) Push(d Dialog) {
	// Each has a name of its own, so that an answer to one that is gone is
	// not taken for another.
	o.seq++
	switch d := d.(type) {
	case *Selector:
		d.seq = o.seq
	case *Ask:
		d.seq = o.seq
	}
	o.stack = append(o.stack, d)
}

func (o *Overlay) Remove(id string) {
	o.stack = slices.DeleteFunc(o.stack, func(d Dialog) bool { return d.ID() == id })
}

func (o *Overlay) Top() Dialog {
	if len(o.stack) == 0 {
		return nil
	}
	return o.stack[len(o.stack)-1]
}

func (o *Overlay) Get(id string) Dialog {
	for _, d := range slices.Backward(o.stack) {
		if d.ID() == id {
			return d
		}
	}
	return nil
}

func (o *Overlay) Contains(id string) bool { return o.Get(id) != nil }
func (o *Overlay) Len() int                { return len(o.stack) }
func (o *Overlay) At(index int) Dialog     { return o.stack[index] }
func (o *Overlay) Clear()                  { o.stack = nil }

// Selector is a list to pick from. Filtering it and moving in it is the
// frontend's: what it was doing comes with each answer.
type Selector struct {
	id, title, subtitle, body string
	hint, empty               string
	items                     []DialogItem
	filter, numbered          bool
	query, cursor             string
	seq                       int
	actions                   []view.Action
}

// NewSelector is a list named id.
func NewSelector(id, title string, items []DialogItem, filter bool) *Selector {
	return &Selector{id: id, title: title, items: items, filter: filter}
}

func (s *Selector) ID() string                  { return s.id }
func (s *Selector) Title() string               { return s.title }
func (s *Selector) SetSubtitle(text string)     { s.subtitle = text }
func (s *Selector) SetBody(text string)         { s.body = text }
func (s *Selector) SetHint(text string)         { s.hint = text }
func (s *Selector) SetEmpty(text string)        { s.empty = text }
func (s *Selector) SetNumbered(numbered bool)   { s.numbered = numbered }
func (s *Selector) SetCursorID(id string)       { s.cursor = id }
func (s *Selector) Query() string               { return s.query }
func (s *Selector) SetQuery(query string)       { s.query = query }
func (s *Selector) SetItemsKeep(i []DialogItem) { s.items = i }

// Selected is the option the cursor is on.
func (s *Selector) Selected() (DialogItem, bool) {
	for _, item := range s.items {
		if item.ID == s.cursor {
			return item, true
		}
	}
	if s.cursor == "" && len(s.items) > 0 {
		return s.items[0], true
	}
	return DialogItem{}, false
}

func (s *Selector) name() string { return dialogName(s.seq) }

func (s *Selector) node() view.Node {
	options := make([]view.Option, len(s.items))
	for i, item := range s.items {
		detail := item.Value
		if detail == "" {
			detail = item.Detail
		}
		options[i] = view.Option{ID: item.ID, Label: item.Label, Detail: detail, Tag: item.Tag, Doc: item.Doc, Search: item.Search, Current: item.Current, Group: item.Group}
	}
	return view.Node{
		ID: s.name(), Kind: view.List, Label: s.title, Detail: s.subtitle, Text: s.body, Options: options,
		Filter: s.filter, Numbered: s.numbered, Cursor: s.cursor, Value: s.query, Hint: s.hint, Empty: s.empty,
		Do: s.name() + "/" + doPick, Actions: s.actions,
	}
}

// Ask is a question answered with a line of text.
type Ask struct {
	id      string
	Prompt  string
	Doc     string
	Hint    string
	Secret  bool
	Link    string
	Initial string
	// Opens has the frontend open Link at once. Code is to be typed there.
	Opens bool
	Code  string
	// Long is for an answer of more than a line.
	Long bool
	err  string
	seq  int
}

func (a *Ask) ID() string            { return a.id }
func (a *Ask) SetErr(message string) { a.err = message }
func (a *Ask) Err() string           { return a.err }
func (a *Ask) name() string          { return dialogName(a.seq) }

func (a *Ask) node() view.Node {
	node := view.Node{
		ID: a.name(), Kind: view.Field, Label: a.Prompt, Text: a.Doc, Hint: a.Hint, Secret: a.Secret,
		Value: a.Initial, URL: a.Link, Open: a.Opens, Detail: a.Code, Do: a.name() + "/" + doAnswer,
		Actions: []view.Action{{Do: a.name() + "/" + doClose, Key: "esc", Label: "cancel"}},
	}
	if a.Long {
		node.Lang = "text"
	}
	if a.err != "" {
		node.Children = []view.Node{{Kind: view.Notice, Tone: view.Error, Text: a.err}}
	}
	return node
}

// What is done with a dialog, after its name.
const (
	doPick    = "pick"
	doAnswer  = "answer"
	doClose   = "close"
	doKey     = "key:"
	doSave    = "save"
	doAccount = "account"
)

func dialogName(seq int) string { return "dialog-" + itoa(seq) }

// dialogEvent is an event for the dialog on the screen; ok is false for one
// that is not, or not any more.
func (a *App) dialogEvent(ev view.Event) (Cmd, bool) {
	name, do, found := strings.Cut(ev.Do, "/")
	if !found || !strings.HasPrefix(name, "dialog-") {
		return nil, false
	}
	switch top := a.overlay.Top().(type) {
	case *Selector:
		if top.name() != name {
			return nil, true
		}
		top.query = ev.Query
		if do != doClose {
			top.cursor = ev.Value
		}
		switch {
		case do == doClose:
			return a.closedDialog(top), true
		case do == doPick:
			if _, ok := top.Selected(); !ok {
				return nil, true
			}
			return a.selectedDialog(top, top.cursor), true
		case do == doKey+doSave:
			return a.saveSelectorDefault(), true
		case do == doKey+doAccount:
			return a.modelAccountAction(), true
		case do == doKey+"away":
			return a.goAway(), true
		case do == doKey+"scope":
			a.toggleResumeScope()
			return nil, true
		}
		for _, key := range a.pick.keys {
			if do == doKey+key.key {
				return key.do(), true
			}
		}
	case *Ask:
		if top.name() != name {
			return nil, true
		}
		if do == doClose {
			return a.closedDialog(top), true
		}
		if validate := a.askSpec.validate; validate != nil && top.id == dialogAsk {
			if err := validate(ev.Value); err != nil {
				top.err = err.Error()
				return nil, true
			}
		}
		return a.answeredDialog(top.id, ev.Value), true
	}
	return nil, true
}

// dialogActions are what can be done with the dialog on top, besides picking.
func (a *App) dialogActions(s *Selector) []view.Action {
	var out []view.Action
	add := func(do, key, label string) {
		out = append(out, view.Action{Do: s.name() + "/" + do, Key: key, Label: label})
	}
	closes := true
	if strings.HasPrefix(s.id, permissionID) {
		if prompt, ok := a.currentPermission(); ok {
			_, closes = rejectOption(prompt)
		}
	}
	for _, key := range a.pick.keys {
		add(doKey+key.key, key.key, key.label)
	}
	switch {
	case s.id == dialogModel:
		add(doKey+doSave, "ctrl+s", "save as default")
		add(doKey+doAccount, "ctrl+a", doAccount)
	case s.id == dialogEffort:
		add(doKey+doSave, "ctrl+s", "save as default")
	case s.id == dialogResume:
		add(doKey+"scope", "tab", "this folder or all")
	case fromAgent(s.id):
		add(doKey+"away", "a", "away: let the model answer")
	}
	if closes {
		label := "cancel"
		if s.id == dialogSetup {
			label = "later"
		}
		add(doClose, "esc", label)
	}
	return out
}
