package overlay

import (
	"slices"
	"strconv"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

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

type Dialog interface {
	ID() string
	Node() view.Node
}

type Overlay struct {
	stack []Dialog
	seq   int
}

func (o *Overlay) Push(d Dialog) {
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

type Selector struct {
	id, title, subtitle, body string
	hint, empty               string
	items                     []DialogItem
	filter, numbered          bool
	query, cursor             string
	seq                       int
	actions                   []view.Action
}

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
func (s *Selector) CursorID() string            { return s.cursor }
func (s *Selector) Query() string               { return s.query }
func (s *Selector) SetQuery(query string)       { s.query = query }
func (s *Selector) SetItemsKeep(i []DialogItem) { s.items = i }
func (s *Selector) Items() []DialogItem         { return s.items }
func (s *Selector) SetActions(actions []view.Action) {
	s.actions = actions
}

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

func (s *Selector) Name() string { return dialogName(s.seq) }

func (s *Selector) Node() view.Node {
	options := make([]view.Option, len(s.items))
	for i, item := range s.items {
		detail := item.Value
		if detail == "" {
			detail = item.Detail
		}
		options[i] = view.Option{ID: item.ID, Label: item.Label, Detail: detail, Tag: item.Tag, Doc: item.Doc, Search: item.Search, Current: item.Current, Group: item.Group}
	}
	return view.Node{
		ID: s.Name(), Kind: view.List, Label: s.title, Detail: s.subtitle, Text: s.body, Options: options,
		Filter: s.filter, Numbered: s.numbered, Cursor: s.cursor, Value: s.query, Hint: s.hint, Empty: s.empty,
		Do: s.Name() + "/" + DoPick, Actions: s.actions,
	}
}

type Ask struct {
	id      string
	Prompt  string
	Doc     string
	Hint    string
	Secret  bool
	Link    string
	Initial string
	Opens   bool
	Code    string
	Long    bool
	err     string
	seq     int
}

func NewAsk(id, prompt string) *Ask {
	return &Ask{id: id, Prompt: prompt}
}

func (a *Ask) ID() string            { return a.id }
func (a *Ask) SetErr(message string) { a.err = message }
func (a *Ask) Err() string           { return a.err }
func (a *Ask) Name() string          { return dialogName(a.seq) }

func (a *Ask) Node() view.Node {
	node := view.Node{
		ID: a.Name(), Kind: view.Field, Label: a.Prompt, Text: a.Doc, Hint: a.Hint, Secret: a.Secret,
		Value: a.Initial, URL: a.Link, Open: a.Opens, Detail: a.Code, Do: a.Name() + "/" + DoAnswer,
		Actions: []view.Action{{Do: a.Name() + "/" + DoClose, Key: "esc", Label: "cancel"}},
	}
	if a.Long {
		node.Lang = "text"
	}
	if a.err != "" {
		node.Children = []view.Node{{Kind: view.Notice, Tone: view.Error, Text: a.err}}
	}
	return node
}

const (
	DoPick    = "pick"
	DoAnswer  = "answer"
	DoClose   = "close"
	DoKey     = "key:"
	DoSave    = "save"
	DoAccount = "account"
)

func dialogName(seq int) string { return "dialog-" + strconv.Itoa(seq) }
