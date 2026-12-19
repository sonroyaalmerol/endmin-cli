package view

import (
	"slices"
	"strings"
)

// Screen is a screen as patches left it. A frontend keeps one to draw from,
// and the daemon one for the frontends that come back.
type Screen struct {
	Slots map[Slot][]Node
	Keys  []Action
	Title string
	// at finds the nodes of the conversation, the one slot that grows long.
	at map[string]int
	// grown holds the text of nodes that grow, which are added to without
	// copying what is there.
	grown map[string]*strings.Builder
}

// NewScreen is an empty screen.
func NewScreen() *Screen {
	return &Screen{Slots: map[Slot][]Node{}, at: map[string]int{}, grown: map[string]*strings.Builder{}}
}

// Apply changes the screen. It says whether the patch was one; what it names
// may be gone, which is no error.
func (s *Screen) Apply(p Patch) bool {
	switch p.Op {
	case Put:
		s.forget(s.Slots[p.Slot])
		s.Slots[p.Slot] = Clone(p.Nodes)
		if p.Slot == Log {
			s.index(0)
		}
	case Add:
		if p.ID != "" {
			if node := s.Find(p.ID); node != nil {
				node.Children = append(node.Children, Clone(p.Nodes)...)
			}
			break
		}
		from := len(s.Slots[p.Slot])
		s.Slots[p.Slot] = append(s.Slots[p.Slot], Clone(p.Nodes)...)
		if p.Slot == Log {
			s.index(from)
		}
	case Swap:
		if node := s.Find(p.ID); node != nil && len(p.Nodes) == 1 {
			delete(s.grown, node.ID)
			s.forget(node.Children)
			*node = Clone(p.Nodes)[0]
		}
	case Head:
		if node := s.Find(p.ID); node != nil && len(p.Nodes) == 1 {
			delete(s.grown, node.ID)
			children := node.Children
			*node = p.Nodes[0]
			node.Children = children
		}
	case Grow:
		if node := s.Find(p.ID); node != nil {
			text := s.grown[p.ID]
			if text == nil || text.Len() != len(node.Text) {
				text = &strings.Builder{}
				text.Grow(2 * (len(node.Text) + len(p.Text)))
				write(text, node.Text)
				s.grown[p.ID] = text
			}
			write(text, p.Text)
			node.Text = text.String()
		}
	case Drop:
		if node := s.Find(p.ID); node != nil {
			delete(s.grown, node.ID)
			s.forget(node.Children)
		}
		if parent, _, nested := cutLast(p.ID); nested {
			if node := s.Find(parent); node != nil {
				node.Children = slices.DeleteFunc(node.Children, func(n Node) bool { return n.ID == p.ID })
			}
			break
		}
		for slot, nodes := range s.Slots {
			if at := slices.IndexFunc(nodes, func(n Node) bool { return n.ID == p.ID }); at >= 0 {
				s.Slots[slot] = slices.Delete(nodes, at, at+1)
				if slot == Log {
					s.index(0)
				}
			}
		}
	case Keys:
		s.Keys = p.Keys
	case Effect:
		if p.Do == Title {
			s.Title = p.Text
		}
	default:
		return false
	}
	return true
}

// Clone is nodes with none of what a patch may change shared with others.
func Clone(nodes []Node) []Node {
	out := slices.Clone(nodes)
	for i := range out {
		if len(out[i].Children) > 0 {
			out[i].Children = Clone(out[i].Children)
		}
	}
	return out
}

// Replacing a subtree also retires the builders of its children. Their
// IDs may be reused with different text of exactly the same length.
func (s *Screen) forget(nodes []Node) {
	for i := range nodes {
		if len(s.grown) == 0 {
			return
		}
		delete(s.grown, nodes[i].ID)
		s.forget(nodes[i].Children)
	}
}

func write(b *strings.Builder, text string) {
	if _, err := b.WriteString(text); err != nil {
		panic(err) // it never fails
	}
}

func (s *Screen) index(from int) {
	if from == 0 {
		clear(s.at)
	}
	for i, node := range s.Slots[Log][from:] {
		s.at[node.ID] = from + i
	}
}

func cutLast(id string) (parent, name string, ok bool) {
	at := strings.LastIndexByte(id, '/')
	if at < 0 {
		return "", id, false
	}
	return id[:at], id[at+1:], true
}

// Find is the node with an ID, or nil.
func (s *Screen) Find(id string) *Node {
	if id == "" {
		return nil
	}
	if parent, _, ok := cutLast(id); ok {
		node := s.Find(parent)
		if node == nil {
			return nil
		}
		// What changes is nearly always among the last.
		for i := range slices.Backward(node.Children) {
			if node.Children[i].ID == id {
				return &node.Children[i]
			}
		}
		return nil
	}
	if at, ok := s.at[id]; ok && at < len(s.Slots[Log]) {
		return &s.Slots[Log][at]
	}
	for slot, nodes := range s.Slots {
		if slot == Log {
			continue
		}
		for i := range nodes {
			if nodes[i].ID == id {
				return &nodes[i]
			}
		}
	}
	return nil
}

// Whole is the patches that make this screen from an empty one.
func (s *Screen) Whole() []Patch {
	out := make([]Patch, 0, len(Slots)+2)
	for _, slot := range Slots {
		// A copy, as the screen goes on changing.
		out = append(out, Patch{Op: Put, Slot: slot, Nodes: Clone(s.Slots[slot])})
	}
	out = append(out, Patch{Op: Keys, Keys: s.Keys})
	if s.Title != "" {
		out = append(out, Patch{Op: Effect, Do: Title, Text: s.Title})
	}
	return out
}

// Same says whether two nodes are drawn the same.
func Same(a, b []Node) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !sameNode(a[i], b[i]) {
			return false
		}
	}
	return true
}

func sameNode(a, b Node) bool {
	if a.ID != b.ID || a.Kind != b.Kind || a.Text != b.Text || a.Tone != b.Tone ||
		a.Lang != b.Lang || a.Label != b.Label || a.Detail != b.Detail ||
		a.Marker != b.Marker || a.State != b.State || a.Since != b.Since ||
		a.Took != b.Took || a.Fold != b.Fold || a.Folded != b.Folded ||
		a.Peek != b.Peek || a.Tail != b.Tail || a.Class != b.Class ||
		a.End != b.End || a.Filter != b.Filter || a.Numbered != b.Numbered ||
		a.Cursor != b.Cursor || a.Empty != b.Empty || a.Value != b.Value ||
		a.Hint != b.Hint || a.Secret != b.Secret || a.URL != b.URL ||
		a.Open != b.Open || a.Do != b.Do {
		return false
	}
	return slices.Equal(a.Spans, b.Spans) &&
		slices.Equal(a.Lines, b.Lines) &&
		slices.Equal(a.Data, b.Data) &&
		slices.Equal(a.Columns, b.Columns) &&
		sameRows(a.Rows, b.Rows) &&
		slices.Equal(a.Points, b.Points) &&
		slices.Equal(a.Options, b.Options) &&
		slices.Equal(a.Actions, b.Actions) &&
		Same(a.Children, b.Children)
}

func sameRows(a, b [][]Cell) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !slices.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}
