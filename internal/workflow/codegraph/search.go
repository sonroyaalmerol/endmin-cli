package codegraph

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type ImpactResult struct {
	Decls      []Decl
	Packages   []string
	Namespaces []string
	Tests      []Decl
}

func (g *Graph) Symbols(query string, limit int) []Decl {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	needle := strings.ToLower(strings.TrimSpace(query))
	if needle == "" {
		return nil
	}
	out := make([]Decl, 0, limit)
	seen := map[string]bool{}
	for _, prefix := range []bool{true, false} {
		for _, decl := range g.Decls {
			if len(out) >= limit {
				return out
			}
			name := strings.ToLower(decl.Name)
			id := strings.ToLower(decl.ID)
			if prefix {
				if !strings.HasPrefix(name, needle) && !strings.HasPrefix(id, needle) {
					continue
				}
			} else if !strings.Contains(name, needle) && !strings.Contains(id, needle) {
				continue
			}
			if seen[decl.ID] {
				continue
			}
			seen[decl.ID] = true
			out = append(out, decl)
		}
	}
	return out
}

func (g *Graph) Definition(sym string) (Decl, error) {
	matches := g.resolve(sym)
	if len(matches) == 0 {
		return Decl{}, fmt.Errorf("%w: %s", ErrNoCodeMatch, sym)
	}
	if len(matches) > 1 {
		names := make([]string, 0, len(matches))
		for _, idx := range matches {
			names = append(names, g.Decls[idx].ID)
		}
		sort.Strings(names)
		if len(names) > 5 {
			names = names[:5]
		}
		return Decl{}, fmt.Errorf("%w: %s matches %s", ErrAmbiguous, sym, strings.Join(names, ", "))
	}
	return g.Decls[matches[0]], nil
}

func (g *Graph) Callers(sym string, depth int) ([]Decl, error) {
	return g.walk(sym, depth, func(id string) []int { return g.in[id] })
}

func (g *Graph) Callees(sym string, depth int) ([]Decl, error) {
	return g.walk(sym, depth, func(id string) []int { return g.out[id] })
}

type Step struct {
	Decl Decl
	Edge string
}

// Path is a shortest chain of calls from one symbol to another, or nil.
func (g *Graph) Path(from, to string) ([]Step, error) {
	starts, ends := g.resolve(from), g.resolve(to)
	for sym, found := range map[string][]int{from: starts, to: ends} {
		if len(found) == 0 {
			return nil, fmt.Errorf("%w: %s", ErrNoCodeMatch, sym)
		}
	}
	const start = -1
	before := make(map[int]int, len(starts))
	queue := slices.Clone(starts)
	for _, idx := range starts {
		before[idx] = start
	}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		if slices.Contains(ends, at) {
			var steps []Step
			for ; at != start; at = before[at] {
				step := Step{Decl: g.Decls[at]}
				if prev := before[at]; prev != start {
					step.Edge = g.edgeLabel(g.Decls[prev].ID, step.Decl.ID)
				}
				steps = append(steps, step)
			}
			slices.Reverse(steps)
			return steps, nil
		}
		for _, next := range g.out[g.Decls[at].ID] {
			if _, seen := before[next]; !seen {
				before[next] = at
				queue = append(queue, next)
			}
		}
	}
	return nil, nil
}

func (g *Graph) edgeLabel(from, to string) string {
	i, _ := slices.BinarySearchFunc(g.Edges, Edge{From: from, To: to}, func(a, b Edge) int {
		return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To))
	})
	if i < len(g.Edges) && g.Edges[i].From == from && g.Edges[i].To == to {
		return g.Edges[i].Label
	}
	return EdgeHeuristic
}

func FormatPath(steps []Step) string {
	lines := make([]string, len(steps))
	for i, step := range steps {
		lines[i] = FormatDecl(step.Decl)
		if step.Edge != "" {
			lines[i] = "calls (" + step.Edge + ") " + lines[i]
		}
	}
	return strings.Join(lines, "\n")
}

func (g *Graph) walk(sym string, depth int, neighbors func(string) []int) ([]Decl, error) {
	seeds := g.resolve(sym)
	if len(seeds) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNoCodeMatch, sym)
	}
	if depth <= 0 {
		depth = 1
	}
	if depth > MaxGraphDepth {
		depth = MaxGraphDepth
	}
	visited := map[int]bool{}
	frontier := make([]int, 0, len(seeds))
	for _, idx := range seeds {
		visited[idx] = true
		frontier = append(frontier, idx)
	}
	var reached []int
	for step := 0; step < depth && len(frontier) > 0; step++ {
		var next []int
		for _, idx := range frontier {
			for _, neighbor := range neighbors(g.Decls[idx].ID) {
				if visited[neighbor] {
					continue
				}
				visited[neighbor] = true
				reached = append(reached, neighbor)
				next = append(next, neighbor)
			}
		}
		frontier = next
	}
	sort.Ints(reached)
	out := make([]Decl, 0, len(reached))
	for _, idx := range reached {
		out = append(out, g.Decls[idx])
	}
	return out, nil
}

func (g *Graph) Impact(files, syms []string) ImpactResult {
	seeds := map[int]bool{}
	for _, file := range files {
		clean := strings.TrimPrefix(strings.TrimSpace(file), "./")
		if clean == "" {
			continue
		}
		for _, idx := range g.byFile[clean] {
			seeds[idx] = true
		}
	}
	for _, sym := range syms {
		for _, idx := range g.resolve(sym) {
			seeds[idx] = true
		}
	}
	reached := make(map[int]bool, len(seeds))
	queue := make([]int, 0, len(seeds))
	for idx := range seeds {
		reached[idx] = true
		queue = append(queue, idx)
	}
	sort.Ints(queue)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range g.in[g.Decls[cur].ID] {
			if reached[next] {
				continue
			}
			reached[next] = true
			queue = append(queue, next)
		}
	}
	indices := make([]int, 0, len(reached))
	for idx := range reached {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	result := ImpactResult{}
	pkgs := map[string]bool{}
	namespaces := map[string]bool{}
	for _, idx := range indices {
		decl := g.Decls[idx]
		result.Decls = append(result.Decls, decl)
		pkgs[decl.Pkg] = true
		if decl.PkgName != "" && !strings.HasSuffix(decl.File, ".go") {
			namespaces[decl.PkgName] = true
		}
		if decl.Test {
			result.Tests = append(result.Tests, decl)
		}
	}
	for name := range pkgs {
		result.Packages = append(result.Packages, name)
	}
	sort.Strings(result.Packages)
	for name := range namespaces {
		result.Namespaces = append(result.Namespaces, name)
	}
	sort.Strings(result.Namespaces)
	return result
}

func (g *Graph) DiffImpact(unifiedDiff string) ImpactResult {
	ranges := DiffRanges(unifiedDiff)
	if len(ranges) == 0 {
		return ImpactResult{}
	}
	var syms []string
	seen := map[string]bool{}
	for _, r := range ranges {
		for _, decl := range g.declsInRange(r.File, r.Start, r.End) {
			if seen[decl.ID] {
				continue
			}
			seen[decl.ID] = true
			syms = append(syms, decl.ID)
		}
	}
	if len(syms) == 0 {
		return ImpactResult{}
	}
	return g.Impact(nil, syms)
}

// DiffRange is the lines Start to End of File, as they are after a change.
type DiffRange struct {
	File       string
	Start, End int
}

// DiffRanges are the places a unified diff changes, one for each hunk. A hunk
// that only removes lines counts as the line it is at.
func DiffRanges(unifiedDiff string) []DiffRange {
	var ranges []DiffRange
	file := ""
	for line := range strings.SplitSeq(unifiedDiff, "\n") {
		switch {
		case strings.HasPrefix(line, "+++ b/"):
			file = strings.TrimSpace(strings.TrimPrefix(line, "+++ b/"))
		case strings.HasPrefix(line, "+++ /dev/null"):
			file = ""
		case strings.HasPrefix(line, "@@ ") && file != "":
			if start, end, ok := hunkRange(line); ok {
				ranges = append(ranges, DiffRange{File: file, Start: start, End: end})
			}
		}
	}
	return ranges
}

func hunkRange(line string) (int, int, bool) {
	_, after, ok := strings.Cut(line, "+")
	if !ok {
		return 0, 0, false
	}
	rest := after
	if space := strings.IndexByte(rest, ' '); space >= 0 {
		rest = rest[:space]
	}
	count := 1
	if comma := strings.IndexByte(rest, ','); comma >= 0 {
		parsed, err := strconv.Atoi(rest[comma+1:])
		if err != nil {
			return 0, 0, false
		}
		count = parsed
		rest = rest[:comma]
	}
	start, err := strconv.Atoi(rest)
	if err != nil {
		return 0, 0, false
	}
	if count <= 0 {
		return start, start, true
	}
	return start, start + count - 1, true
}

func FormatDecl(decl Decl) string {
	label := decl.Kind
	if decl.Test {
		label = "test"
	}
	ref := decl.ID
	if strings.HasPrefix(decl.ID, decl.File+":") && decl.Name != "" {
		name := decl.Name
		if decl.Recv != "" {
			name = decl.Recv + "." + name
		}
		ref = name + " " + decl.ID
	}
	if decl.EndLine > decl.Line {
		return fmt.Sprintf("%s:%d-%d %s %s", decl.File, decl.Line, decl.EndLine, label, ref)
	}
	return fmt.Sprintf("%s:%d %s %s", decl.File, decl.Line, label, ref)
}

func FormatDecls(decls []Decl) string {
	if len(decls) == 0 {
		return "No declarations match."
	}
	lines := make([]string, 0, len(decls))
	for _, decl := range decls {
		lines = append(lines, FormatDecl(decl))
	}
	return strings.Join(lines, "\n")
}

// Impact results are capped: the model needs which tests to run and the
// nearest callers, not every one of a hundred.
const (
	impactTestNames = 40
	impactDecls     = 20
)

func FormatImpact(result ImpactResult) string {
	if len(result.Decls) == 0 {
		return "No declarations are affected."
	}
	lines := []string{fmt.Sprintf("affected decls=%d packages=%d tests=%d", len(result.Decls), len(result.Packages), len(result.Tests))}
	if len(result.Packages) > 0 {
		lines = append(lines, "packages: "+strings.Join(result.Packages, ", "))
	}
	if len(result.Namespaces) > 0 {
		lines = append(lines, "namespaces: "+strings.Join(result.Namespaces, ", "))
	}
	var files []string
	byFile := map[string][]string{}
	shown := 0
	for _, decl := range result.Tests {
		if shown == impactTestNames {
			break
		}
		if _, ok := byFile[decl.File]; !ok {
			files = append(files, decl.File)
		}
		byFile[decl.File] = append(byFile[decl.File], decl.Name)
		shown++
	}
	for _, file := range files {
		lines = append(lines, "tests "+file+": "+strings.Join(byFile[file], ", "))
	}
	if more := len(result.Tests) - shown; more > 0 {
		lines = append(lines, fmt.Sprintf("… %d more tests in the packages above", more))
	}
	listed, hidden := 0, 0
	for _, decl := range result.Decls {
		switch {
		case decl.Test:
		case listed < impactDecls:
			lines = append(lines, "decl "+FormatDecl(decl))
			listed++
		default:
			hidden++
		}
	}
	if hidden > 0 {
		lines = append(lines, fmt.Sprintf("… %d more decls; code_callers lists the callers of one", hidden))
	}
	return strings.Join(lines, "\n")
}

func FormatSummary(g *Graph) string {
	if g == nil {
		return "graph: unavailable"
	}
	return fmt.Sprintf("graph: decls=%d edges=%d precise=%t", len(g.Decls), len(g.Edges), g.Precise)
}

type sourceFile struct {
	rel string
	abs string
}

type sourceImporter struct {
	fset  *token.FileSet
	files map[string][]sourceFile
	buf   []byte
	cache map[string]*types.Package
	busy  map[string]bool
}

func (s *sourceImporter) Import(path string) (*types.Package, error) {
	if pkg, ok := s.cache[path]; ok {
		return pkg, nil
	}
	if s.busy[path] {
		return s.stub(path), nil
	}
	refs, ok := s.files[path]
	if !ok || len(refs) == 0 {
		return s.stub(path), nil
	}
	s.busy[path] = true
	defer delete(s.busy, path)
	files := make([]*ast.File, 0, len(refs))
	for _, ref := range refs {
		src, err := readSourceFile(ref.abs, &s.buf)
		if err != nil {
			return s.stub(path), nil
		}
		file, parseErr := parser.ParseFile(s.fset, ref.rel, src, parser.SkipObjectResolution)
		if file == nil {
			return s.stub(path), nil
		}
		if parseErr != nil && len(file.Decls) == 0 {
			return s.stub(path), nil
		}
		files = append(files, file)
	}
	conf := types.Config{Importer: s, Error: func(error) {}, DisableUnusedImportCheck: true, FakeImportC: true}
	pkg, err := conf.Check(path, s.fset, files, nil)
	if pkg == nil {
		return s.stub(path), nil
	}
	s.cache[path] = pkg
	if err != nil && !pkg.Complete() {
		pkg.MarkComplete()
	}
	return pkg, nil
}

func (s *sourceImporter) stub(path string) *types.Package {
	pkg := types.NewPackage(path, importBase(path))
	pkg.MarkComplete()
	s.cache[path] = pkg
	return pkg
}

func refine(units map[string]*unit) (map[sitePos][]string, bool) {
	groups := map[string][]sourceFile{}
	for _, u := range units {
		groups[u.pkg] = append(groups[u.pkg], sourceFile{rel: u.rel, abs: u.abs})
	}
	exact := map[sitePos][]string{}
	checked := false
	for pkg, refs := range groups {
		fset := token.NewFileSet()
		var buf []byte
		files := make([]*ast.File, 0, len(refs))
		rels := make([]string, 0, len(refs))
		parsed := true
		for _, ref := range refs {
			src, err := readSourceFile(ref.abs, &buf)
			if err != nil {
				parsed = false
				break
			}
			file, parseErr := parser.ParseFile(fset, ref.rel, src, parser.SkipObjectResolution)
			if file == nil {
				parsed = false
				break
			}
			if parseErr != nil && len(file.Decls) == 0 {
				parsed = false
				break
			}
			files = append(files, file)
			rels = append(rels, ref.rel)
		}
		if !parsed {
			continue
		}
		typeInfo := &types.Info{
			Selections: map[*ast.SelectorExpr]*types.Selection{},
			Uses:       map[*ast.Ident]types.Object{},
		}
		importer := &sourceImporter{fset: fset, files: groups, cache: map[string]*types.Package{}, busy: map[string]bool{}}
		conf := types.Config{Importer: importer, Error: func(error) {}, DisableUnusedImportCheck: true, FakeImportC: true}
		checkedPkg, err := conf.Check(pkg, fset, files, typeInfo)
		if checkedPkg == nil {
			continue
		}
		if err != nil && !checkedPkg.Complete() {
			checkedPkg.MarkComplete()
		}
		checked = true
		for i, file := range files {
			rel := rels[i]
			ast.Inspect(file, func(n ast.Node) bool {
				call, astOK := n.(*ast.CallExpr)
				if !astOK {
					return true
				}
				sel := callSelector(call.Fun)
				if sel == nil {
					return true
				}
				selection := typeInfo.Selections[sel]
				if selection == nil {
					return true
				}
				fn, fnOK := selection.Obj().(*types.Func)
				if !fnOK {
					return true
				}
				if id := typeFuncID(fn); id != "" {
					pos := fset.Position(call.Pos())
					key := sitePos{rel: rel, line: pos.Line, col: pos.Column}
					exact[key] = append(exact[key], id)
				}
				return true
			})
		}
	}
	return exact, checked
}

func typeFuncID(fn *types.Func) string {
	if fn == nil || fn.Pkg() == nil {
		return ""
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok {
		return ""
	}
	if sig.Recv() == nil {
		return fn.Pkg().Path() + "." + fn.Name()
	}
	name := typeRecvName(sig.Recv().Type())
	if name == "" {
		return ""
	}
	return fn.Pkg().Path() + "." + name + "." + fn.Name()
}

func typeRecvName(typ types.Type) string {
	switch node := typ.(type) {
	case *types.Pointer:
		return typeRecvName(node.Elem())
	case *types.Named:
		if node.Obj() == nil {
			return ""
		}
		return node.Obj().Name()
	case *types.Alias:
		return typeRecvName(types.Unalias(node))
	}
	return strings.TrimPrefix(typ.String(), "*")
}
