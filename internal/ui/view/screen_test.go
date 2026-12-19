package view_test

import (
	"fmt"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func populatedNode() view.Node {
	return view.Node{
		ID:       "composer",
		Kind:     view.List,
		Text:     "text",
		Tone:     view.Strong,
		Spans:    []view.Span{{Text: "a", Tone: view.Accent}, {Text: "b"}},
		Lang:     "go",
		Label:    "label",
		Detail:   "detail",
		Marker:   "●",
		State:    view.Running,
		Since:    1234,
		Took:     5678,
		Fold:     true,
		Folded:   true,
		Peek:     2,
		Tail:     true,
		Class:    "block",
		End:      true,
		Children: []view.Node{{ID: "child", Kind: view.Text, Text: "child text"}},
		Lines:    []view.Line{{Op: "+", Old: 1, New: 2, Text: "added"}},
		Data:     []byte{1, 2, 3},
		Columns:  []view.Column{{Label: "name", Right: true}},
		Rows:     [][]view.Cell{{{Text: "a", Tone: view.Dim}, {Text: "b"}}},
		Points:   []view.Point{{Label: "p", Value: 1.5, Text: "1.5"}},
		Options:  []view.Option{{ID: "one", Label: "One", Detail: "d", Tag: "t", Doc: "doc", Search: "s", Current: true, Group: "g"}},
		Filter:   true,
		Numbered: true,
		Cursor:   "one",
		Empty:    "nothing here",
		Value:    "value",
		Hint:     "hint",
		Secret:   true,
		URL:      "https://example.com",
		Open:     true,
		Do:       "act",
		Actions:  []view.Action{{Do: "act", Label: "Act", Key: "ctrl+a", Danger: true}},
	}
}

func TestSameAcceptsEqualPopulatedNodes(t *testing.T) {
	a := []view.Node{populatedNode()}
	b := []view.Node{populatedNode()}
	if !view.Same(a, b) {
		t.Fatal("Same returned false for equal nodes, want true")
	}
}

func TestSameComparesEveryNodeField(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*view.Node)
	}{
		{"ID", func(n *view.Node) { n.ID = "other" }},
		{"Kind", func(n *view.Node) { n.Kind = view.Text }},
		{"Text", func(n *view.Node) { n.Text = "other" }},
		{"Tone", func(n *view.Node) { n.Tone = view.Plain }},
		{"Spans", func(n *view.Node) { n.Spans = n.Spans[:1] }},
		{"Lang", func(n *view.Node) { n.Lang = "rust" }},
		{"Label", func(n *view.Node) { n.Label = "other" }},
		{"Detail", func(n *view.Node) { n.Detail = "other" }},
		{"Marker", func(n *view.Node) { n.Marker = "○" }},
		{"State", func(n *view.Node) { n.State = view.Done }},
		{"Since", func(n *view.Node) { n.Since = 1235 }},
		{"Took", func(n *view.Node) { n.Took = 5679 }},
		{"Fold", func(n *view.Node) { n.Fold = false }},
		{"Folded", func(n *view.Node) { n.Folded = false }},
		{"Peek", func(n *view.Node) { n.Peek = 3 }},
		{"Tail", func(n *view.Node) { n.Tail = false }},
		{"Class", func(n *view.Node) { n.Class = "other" }},
		{"End", func(n *view.Node) { n.End = false }},
		{"Children", func(n *view.Node) { n.Children = nil }},
		{"Lines", func(n *view.Node) { n.Lines = nil }},
		{"Data", func(n *view.Node) { n.Data = []byte{1, 2, 4} }},
		{"Columns", func(n *view.Node) { n.Columns = nil }},
		{"Rows", func(n *view.Node) { n.Rows = nil }},
		{"Points", func(n *view.Node) { n.Points = nil }},
		{"Options", func(n *view.Node) { n.Options = nil }},
		{"Filter", func(n *view.Node) { n.Filter = false }},
		{"Numbered", func(n *view.Node) { n.Numbered = false }},
		{"Cursor", func(n *view.Node) { n.Cursor = "other" }},
		{"Empty", func(n *view.Node) { n.Empty = "other" }},
		{"Value", func(n *view.Node) { n.Value = "other" }},
		{"Hint", func(n *view.Node) { n.Hint = "other" }},
		{"Secret", func(n *view.Node) { n.Secret = false }},
		{"URL", func(n *view.Node) { n.URL = "https://other.example" }},
		{"Open", func(n *view.Node) { n.Open = false }},
		{"Do", func(n *view.Node) { n.Do = "other" }},
		{"Actions", func(n *view.Node) { n.Actions = nil }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := populatedNode()
			b := populatedNode()
			c.mutate(&b)
			if view.Same([]view.Node{a}, []view.Node{b}) {
				t.Fatalf("Same returned true when Node.%s differs, want false", c.name)
			}
		})
	}
}

func TestSameComparesEveryNestedField(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*view.Node)
	}{
		{"Span.Text", func(n *view.Node) { n.Spans[0].Text = "other" }},
		{"Span.Tone", func(n *view.Node) { n.Spans[0].Tone = view.Plain }},
		{"Line.Op", func(n *view.Node) { n.Lines[0].Op = "-" }},
		{"Line.Old", func(n *view.Node) { n.Lines[0].Old = 9 }},
		{"Line.New", func(n *view.Node) { n.Lines[0].New = 9 }},
		{"Line.Text", func(n *view.Node) { n.Lines[0].Text = "other" }},
		{"Cell.Text", func(n *view.Node) { n.Rows[0][0].Text = "other" }},
		{"Cell.Tone", func(n *view.Node) { n.Rows[0][0].Tone = view.Plain }},
		{"Column.Label", func(n *view.Node) { n.Columns[0].Label = "other" }},
		{"Column.Right", func(n *view.Node) { n.Columns[0].Right = false }},
		{"Point.Label", func(n *view.Node) { n.Points[0].Label = "other" }},
		{"Point.Value", func(n *view.Node) { n.Points[0].Value = 2.5 }},
		{"Point.Text", func(n *view.Node) { n.Points[0].Text = "other" }},
		{"Option.ID", func(n *view.Node) { n.Options[0].ID = "other" }},
		{"Option.Label", func(n *view.Node) { n.Options[0].Label = "other" }},
		{"Option.Detail", func(n *view.Node) { n.Options[0].Detail = "other" }},
		{"Option.Tag", func(n *view.Node) { n.Options[0].Tag = "other" }},
		{"Option.Doc", func(n *view.Node) { n.Options[0].Doc = "other" }},
		{"Option.Search", func(n *view.Node) { n.Options[0].Search = "other" }},
		{"Option.Current", func(n *view.Node) { n.Options[0].Current = false }},
		{"Option.Group", func(n *view.Node) { n.Options[0].Group = "other" }},
		{"Action.Do", func(n *view.Node) { n.Actions[0].Do = "other" }},
		{"Action.Label", func(n *view.Node) { n.Actions[0].Label = "other" }},
		{"Action.Key", func(n *view.Node) { n.Actions[0].Key = "esc" }},
		{"Action.Danger", func(n *view.Node) { n.Actions[0].Danger = false }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := populatedNode()
			b := populatedNode()
			c.mutate(&b)
			if view.Same([]view.Node{a}, []view.Node{b}) {
				t.Fatalf("Same returned true when %s differs, want false", c.name)
			}
		})
	}
}

func TestSameComparesNestedChildren(t *testing.T) {
	a := []view.Node{{ID: "parent", Kind: view.Block, Children: []view.Node{
		{ID: "parent/one", Kind: view.Block, Children: []view.Node{{ID: "parent/one/a", Kind: view.Text, Text: "a"}}},
	}}}
	b := []view.Node{{ID: "parent", Kind: view.Block, Children: []view.Node{
		{ID: "parent/one", Kind: view.Block, Children: []view.Node{{ID: "parent/one/a", Kind: view.Text, Text: "b"}}},
	}}}
	if view.Same(a, b) {
		t.Fatal("Same returned true when a grandchild differs, want false")
	}
}

func TestSameComparesRowCells(t *testing.T) {
	a := []view.Node{{ID: "table", Kind: view.Table, Rows: [][]view.Cell{{{Text: "a"}, {Text: "b"}}}}}
	b := []view.Node{{ID: "table", Kind: view.Table, Rows: [][]view.Cell{{{Text: "a"}}}}}
	if view.Same(a, b) {
		t.Fatal("Same returned true when a row has fewer cells, want false")
	}
}

func TestSameComparesActionOrder(t *testing.T) {
	a := []view.Node{{ID: "table", Kind: view.Table, Actions: []view.Action{{Do: "x"}, {Do: "y"}}}}
	b := []view.Node{{ID: "table", Kind: view.Table, Actions: []view.Action{{Do: "y"}, {Do: "x"}}}}
	if view.Same(a, b) {
		t.Fatal("Same returned true when action order differs, want false")
	}
}

func TestSameTreatsNilAndEmptySlicesAlike(t *testing.T) {
	a := view.Node{
		ID:       "one",
		Kind:     view.Table,
		Spans:    []view.Span{},
		Children: []view.Node{},
		Lines:    []view.Line{},
		Data:     []byte{},
		Columns:  []view.Column{},
		Rows:     [][]view.Cell{{}},
		Points:   []view.Point{},
		Options:  []view.Option{},
		Actions:  []view.Action{},
	}
	b := view.Node{
		ID:       "one",
		Kind:     view.Table,
		Spans:    nil,
		Children: nil,
		Lines:    nil,
		Data:     nil,
		Columns:  nil,
		Rows:     [][]view.Cell{nil},
		Points:   nil,
		Options:  nil,
		Actions:  nil,
	}
	if !view.Same([]view.Node{a}, []view.Node{b}) {
		t.Fatal("Same returned false for nil versus empty slices, want true")
	}
}

func TestSameComparesNodeCount(t *testing.T) {
	a := []view.Node{{ID: "a", Kind: view.Text}}
	b := []view.Node{{ID: "a", Kind: view.Text}, {ID: "b", Kind: view.Text}}
	if view.Same(a, b) {
		t.Fatal("Same returned true for slices of different lengths, want false")
	}
}

func composerNodes() []view.Node {
	nodes := make([]view.Node, 0, 42)
	nodes = append(nodes, view.Node{
		ID:     "composer",
		Kind:   view.Composer,
		Value:  "write the thing",
		Hint:   "Say what you want done…",
		Do:     view.Send,
		Secret: false,
		URL:    "https://example.com/thread",
		Open:   true,
		Options: []view.Option{{
			ID:     "full",
			Label:  "full option",
			Detail: "detail",
			Tag:    "command",
			Doc:    "documentation",
			Search: "search terms",
			Group:  "commands",
		}},
	})
	for i := range 30 {
		nodes = append(nodes, view.Node{
			ID:     fmt.Sprintf("option-%d", i),
			Kind:   view.List,
			Label:  fmt.Sprintf("option %d", i),
			Detail: fmt.Sprintf("does thing %d", i),
			Filter: true,
			Cursor: "option-1",
		})
	}
	nodes = append(nodes,
		view.Node{
			ID:      "status",
			Kind:    view.Status,
			Label:   "running",
			State:   view.Running,
			Marker:  "●",
			Since:   1700000000,
			Took:    1200,
			Actions: []view.Action{{Do: "cancel", Label: "Cancel", Key: "esc", Danger: true}},
		},
		view.Node{
			ID:    "message",
			Kind:  view.Message,
			Spans: []view.Span{{Text: "hello ", Tone: view.Strong}, {Text: "world", Tone: view.Dim}},
		},
		view.Node{
			ID:     "block",
			Kind:   view.Block,
			Label:  "command",
			Detail: "git status",
			Class:  "block",
			Fold:   true,
			Folded: false,
			Peek:   2,
			Tail:   true,
			Children: []view.Node{
				{ID: "block/output", Kind: view.Text, Text: "ok", Tone: view.Success},
				{ID: "block/diff", Kind: view.Diff, Lang: "go", Lines: []view.Line{{Op: "+", Old: 1, New: 2, Text: "x := 1"}}},
			},
		},
		view.Node{
			ID:      "table",
			Kind:    view.Table,
			Columns: []view.Column{{Label: "name"}, {Label: "time", Right: true}},
			Rows:    [][]view.Cell{{{Text: "a"}, {Text: "1"}}, {{Text: "b"}, {Text: "2"}}},
			End:     true,
		},
		view.Node{
			ID:     "chart",
			Kind:   view.Chart,
			Points: []view.Point{{Label: "turn", Value: 1.5, Text: "1.5s"}, {Label: "tool", Value: 2.5, Text: "2.5s"}},
			Empty:  "no data",
		},
		view.Node{
			ID:       "field",
			Kind:     view.Field,
			Numbered: true,
			Value:    "abc",
			Hint:     "type",
			Data:     []byte{1, 2, 3},
			Actions:  []view.Action{{Do: "submit", Label: "Save", Key: "enter"}},
		},
	)
	return nodes
}

var sameSink bool

func BenchmarkSame(b *testing.B) {
	a := composerNodes()
	c := composerNodes()
	if !view.Same(a, c) {
		b.Fatal("Same returned false for equal composer nodes, want true")
	}
	b.ReportAllocs()
	for b.Loop() {
		sameSink = view.Same(a, c)
	}
	if allocs := testing.AllocsPerRun(100, func() { sameSink = view.Same(a, c) }); allocs != 0 {
		b.Fatalf("Same allocations per comparison = %v, want 0", allocs)
	}
}

func TestGrowthAfterReplacement(t *testing.T) {
	s := view.NewScreen()
	add := view.Patch{Op: view.Add, Slot: view.Log, Nodes: []view.Node{{ID: "a", Children: []view.Node{{ID: "a/b", Text: "new"}}}}}
	s.Apply(add)
	s.Apply(view.Patch{Op: view.Grow, ID: "a", Text: "old"})
	s.Apply(view.Patch{Op: view.Head, ID: "a", Nodes: []view.Node{{ID: "a", Text: "new"}}})
	s.Apply(view.Patch{Op: view.Grow, ID: "a", Text: "!"})
	if got := s.Find("a").Text; got != "new!" {
		t.Fatalf("header text = %q", got)
	}
	s.Apply(view.Patch{Op: view.Grow, ID: "a/b", Text: "!"})
	s.Apply(view.Patch{Op: view.Drop, ID: "a"})
	s.Apply(view.Patch{Op: view.Add, Slot: view.Log, Nodes: []view.Node{{ID: "a", Children: []view.Node{{ID: "a/b", Text: "next"}}}}})
	s.Apply(view.Patch{Op: view.Grow, ID: "a/b", Text: "!"})
	if got := s.Find("a/b").Text; got != "next!" {
		t.Fatalf("child text = %q", got)
	}
}
