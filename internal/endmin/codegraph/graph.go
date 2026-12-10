package codegraph

import (
	"errors"
	"sort"
	"strings"
)

const (
	LabelExact     = "exact"
	LabelHeuristic = "heuristic"

	KindFunc   = "func"
	KindMethod = "method"
	KindType   = "type"

	MaxDepth = 5
)

var (
	ErrNoMatch   = errors.New("codegraph: no declaration matches")
	ErrAmbiguous = errors.New("codegraph: the symbol is ambiguous")
	ErrBadRoot   = errors.New("codegraph: the workspace root is required")
)

type Decl struct {
	ID      string
	Pkg     string
	Name    string
	Recv    string
	Kind    string
	File    string
	Line    int
	EndLine int
	Test    bool
}

type Edge struct {
	From  string
	To    string
	Label string
}

type Graph struct {
	Root    string
	Decls   []Decl
	Edges   []Edge
	Imports map[string]map[string]string
	Precise bool

	byID    map[string]int
	byName  map[string][]int
	byFile  map[string][]int
	out     map[string][]int
	in      map[string][]int
	edgeSet map[Edge]bool
}

func (g *Graph) indexDecls() {
	g.byID = make(map[string]int, len(g.Decls))
	g.byName = make(map[string][]int, len(g.Decls))
	g.byFile = make(map[string][]int, len(g.Decls))
	for i, decl := range g.Decls {
		if _, ok := g.byID[decl.ID]; !ok {
			g.byID[decl.ID] = i
		}
		name := strings.ToLower(decl.Name)
		g.byName[name] = append(g.byName[name], i)
		g.byFile[decl.File] = append(g.byFile[decl.File], i)
	}
}

func (g *Graph) indexEdges() {
	g.out = make(map[string][]int, len(g.Decls))
	g.in = make(map[string][]int, len(g.Decls))
	for _, edge := range g.Edges {
		from, ok := g.byID[edge.From]
		if !ok {
			continue
		}
		to, ok := g.byID[edge.To]
		if !ok {
			continue
		}
		g.out[edge.From] = append(g.out[edge.From], to)
		g.in[edge.To] = append(g.in[edge.To], from)
	}
}

func (g *Graph) addEdge(edge Edge) bool {
	if g.edgeSet == nil {
		g.edgeSet = map[Edge]bool{}
	}
	if g.edgeSet[edge] {
		return false
	}
	g.edgeSet[edge] = true
	g.Edges = append(g.Edges, edge)
	return true
}

func (g *Graph) sort() {
	sort.SliceStable(g.Decls, func(i, j int) bool {
		left, right := g.Decls[i], g.Decls[j]
		if left.File != right.File {
			return left.File < right.File
		}
		if left.Line != right.Line {
			return left.Line < right.Line
		}
		if left.Name != right.Name {
			return left.Name < right.Name
		}
		return left.ID < right.ID
	})
	sort.SliceStable(g.Edges, func(i, j int) bool {
		left, right := g.Edges[i], g.Edges[j]
		if left.From != right.From {
			return left.From < right.From
		}
		if left.To != right.To {
			return left.To < right.To
		}
		return left.Label < right.Label
	})
}

func (g *Graph) declare(decl Decl) bool {
	if _, ok := g.byID[decl.ID]; ok {
		return false
	}
	g.Decls = append(g.Decls, decl)
	return true
}

func (g *Graph) resolve(sym string) []int {
	sym = strings.TrimSpace(sym)
	sym = strings.TrimPrefix(sym, "./")
	if sym == "" {
		return nil
	}
	var exact []int
	if idx, ok := g.byID[sym]; ok {
		exact = append(exact, idx)
	}
	for i, decl := range g.Decls {
		if decl.ID != sym && !strings.HasSuffix(decl.ID, "."+sym) {
			continue
		}
		if !containsInt(exact, i) {
			exact = append(exact, i)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return g.byName[strings.ToLower(sym)]
}

func containsInt(values []int, want int) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func (g *Graph) declsInRange(file string, start, end int) []Decl {
	var out []Decl
	for _, idx := range g.byFile[file] {
		decl := g.Decls[idx]
		if decl.Line <= end && decl.EndLine >= start {
			out = append(out, decl)
		}
	}
	if len(out) > 0 || start <= 0 {
		return out
	}
	file = strings.TrimPrefix(file, "./")
	var nearest Decl
	found := false
	for _, idx := range g.byFile[file] {
		decl := g.Decls[idx]
		if decl.Line > start {
			continue
		}
		if !found || decl.Line > nearest.Line {
			nearest = decl
			found = true
		}
	}
	if found {
		out = append(out, nearest)
	}
	return out
}
