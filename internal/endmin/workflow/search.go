package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"go/ast"
	"go/token"
	"go/types"
	"sort"
	"strconv"
	"strings"
)

const (
	searchDefault = 5
	searchMax     = 50
)

type KnowledgeScope string

const (
	KnowledgeScopeRun     KnowledgeScope = "run"
	KnowledgeScopeProject KnowledgeScope = "project"
)

type KnowledgeHit struct {
	Run     string
	Stage   string
	File    string
	Heading string
	Ordinal int
	Text    string
	Score   float64
}

func KnowledgeSearch(ctx context.Context, db *base.DB, query string, scope KnowledgeScope, runID, cwd string, k int) ([]KnowledgeHit, error) {
	if db == nil {
		return nil, ErrKnowledgeNoStore
	}
	if k <= 0 {
		k = searchDefault
	}
	if k > searchMax {
		k = searchMax
	}
	project := newCorpus()
	if err := db.View(func(tx *base.Tx) error {
		project = loadCorpus(tx, cwd)
		return nil
	}); err != nil {
		return nil, err
	}
	vectors, err := KnowledgeHashedTFIDF{Corpus: project}.Embed(ctx, []string{query})
	if err != nil {
		return nil, err
	}
	runs := []string{runID}
	if scope == KnowledgeScopeProject {
		runs, err = projectRuns(db, cwd)
		if err != nil {
			return nil, err
		}
	}
	var hits []KnowledgeHit
	for _, run := range runs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		found, err := runHits(db, run, vectors[0])
		if err != nil {
			return nil, err
		}
		hits = append(hits, found...)
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		if hits[i].Run != hits[j].Run {
			return hits[i].Run < hits[j].Run
		}
		return hits[i].Ordinal < hits[j].Ordinal
	})
	if len(hits) > k {
		hits = hits[:k]
	}
	return hits, nil
}

func runHits(db *base.DB, runID string, query []float32) ([]KnowledgeHit, error) {
	var hits []KnowledgeHit
	err := db.View(func(tx *base.Tx) error {
		return tx.Scan(KnowledgeVectorBucket, runID+"/vec/", func(key string, value []byte) error {
			id, vector, err := decodeVector(value)
			if err != nil || id != embedderID {
				return nil
			}
			ordinal, err := strconv.Atoi(strings.TrimPrefix(key, runID+"/vec/"))
			if err != nil {
				return nil
			}
			raw, ok := tx.Get(KnowledgeChunkBucket, chunkKey(runID, ordinal))
			if !ok {
				return nil
			}
			var chunk KnowledgeChunk
			if err := json.Unmarshal(raw, &chunk); err != nil {
				return nil
			}
			score := cosine(query, vector)
			if score <= 0 {
				return nil
			}
			hits = append(hits, KnowledgeHit{
				Run:     runID,
				Stage:   chunk.Stage,
				File:    chunk.File,
				Heading: chunk.Heading,
				Ordinal: chunk.Ordinal,
				Text:    chunk.Text,
				Score:   score,
			})
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return hits, nil
}

func projectRuns(db *base.DB, cwd string) ([]string, error) {
	var runs []string
	err := db.View(func(tx *base.Tx) error {
		return tx.Scan(KnowledgeVectorBucket, "run/", func(key string, value []byte) error {
			var meta runMeta
			if err := json.Unmarshal(value, &meta); err != nil {
				return nil
			}
			if cwd == "" || meta.Cwd != cwd {
				return nil
			}
			runs = append(runs, strings.TrimPrefix(key, "run/"))
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(runs)
	return runs, nil
}

func KnowledgeSnippet(text string, limit int) string {
	trimmed := strings.TrimSpace(text)
	if len(trimmed) <= limit {
		return trimmed
	}
	cut := limit
	for cut > 0 && trimmed[cut]&0xc0 == 0x80 {
		cut--
	}
	return trimmed[:cut] + "…"
}

type ImpactResult struct {
	Decls      []Decl
	Packages   []string
	Namespaces []string
	Tests      []Decl
}

func (g *CodeGraph) Symbols(query string, limit int) []Decl {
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

func (g *CodeGraph) Definition(sym string) (Decl, error) {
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

func (g *CodeGraph) Callers(sym string, depth int) ([]Decl, error) {
	return g.walk(sym, depth, func(id string) []int { return g.in[id] })
}

func (g *CodeGraph) Callees(sym string, depth int) ([]Decl, error) {
	return g.walk(sym, depth, func(id string) []int { return g.out[id] })
}

func (g *CodeGraph) walk(sym string, depth int, neighbors func(string) []int) ([]Decl, error) {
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

func (g *CodeGraph) Impact(files, syms []string) ImpactResult {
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

func (g *CodeGraph) DiffImpact(unifiedDiff string) ImpactResult {
	var ranges []diffRange
	file := ""
	for line := range strings.SplitSeq(unifiedDiff, "\n") {
		switch {
		case strings.HasPrefix(line, "+++ b/"):
			file = strings.TrimRight(strings.TrimPrefix(line, "+++ b/"), whitespaceChars)
		case strings.HasPrefix(line, "+++ /dev/null"):
			file = ""
		case strings.HasPrefix(line, "@@ "):
			if file == "" {
				continue
			}
			start, end, ok := hunkRange(line)
			if !ok {
				continue
			}
			ranges = append(ranges, diffRange{file: file, start: start, end: end})
		}
	}
	if len(ranges) == 0 {
		return ImpactResult{}
	}
	var syms []string
	seen := map[string]bool{}
	for _, r := range ranges {
		for _, decl := range g.declsInRange(r.file, r.start, r.end) {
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

const whitespaceChars = " \t\n\v\f\r"

type diffRange struct {
	file  string
	start int
	end   int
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
	for _, decl := range result.Tests {
		lines = append(lines, "test "+FormatDecl(decl))
	}
	for _, decl := range result.Decls {
		if decl.Test {
			continue
		}
		lines = append(lines, "decl "+FormatDecl(decl))
	}
	return strings.Join(lines, "\n")
}

func FormatSummary(g *CodeGraph) string {
	if g == nil {
		return "graph: unavailable"
	}
	return fmt.Sprintf("graph: decls=%d edges=%d precise=%t", len(g.Decls), len(g.Edges), g.Precise)
}

type sourceImporter struct {
	fset  *token.FileSet
	files map[string][]*ast.File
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
	files, ok := s.files[path]
	if !ok || len(files) == 0 {
		return s.stub(path), nil
	}
	s.busy[path] = true
	defer delete(s.busy, path)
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

func refine(fset *token.FileSet, units map[string]*unit) (map[*ast.CallExpr][]string, bool) {
	groups := map[string][]*ast.File{}
	for _, u := range units {
		groups[u.pkg] = append(groups[u.pkg], u.file)
	}
	exact := map[*ast.CallExpr][]string{}
	checked := false
	for pkg, files := range groups {
		info := &types.Info{
			Selections: map[*ast.SelectorExpr]*types.Selection{},
			Uses:       map[*ast.Ident]types.Object{},
		}
		importer := &sourceImporter{fset: fset, files: groups, cache: map[string]*types.Package{}, busy: map[string]bool{}}
		conf := types.Config{Importer: importer, Error: func(error) {}, DisableUnusedImportCheck: true, FakeImportC: true}
		checkedPkg, err := conf.Check(pkg, fset, files, info)
		if checkedPkg == nil {
			continue
		}
		if err != nil && !checkedPkg.Complete() {
			checkedPkg.MarkComplete()
		}
		checked = true
		for _, file := range files {
			ast.Inspect(file, func(n ast.Node) bool {
				call, astOK := n.(*ast.CallExpr)
				if !astOK {
					return true
				}
				sel, _ := calleeParts(call.Fun)
				if sel == nil {
					return true
				}
				selection := info.Selections[sel]
				if selection == nil {
					return true
				}
				fn, fnOK := selection.Obj().(*types.Func)
				if !fnOK {
					return true
				}
				if id := typeFuncID(fn); id != "" {
					exact[call] = append(exact[call], id)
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
