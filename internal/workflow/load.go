package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type CodeGraphOptions struct {
	Precise bool
	Env     []string
}

type listPackage struct {
	ImportPath   string
	Dir          string
	Name         string
	GoFiles      []string
	TestGoFiles  []string
	XTestGoFiles []string
}

type unit struct {
	rel        string
	abs        string
	pkg        string
	importPath string
	imports    map[string]string
	file       *ast.File
	decls      []Decl
	qualified  []qualifiedName
	sites      []callSite
	size       int64
	modTime    int64
}

type qualifiedName struct {
	qual string
	name string
	pkg  bool
}

type callSite struct {
	from    string
	pkg     string
	imports map[string]string
	call    *ast.CallExpr
}

type state struct {
	root     string
	precise  bool
	env      []string
	fset     *token.FileSet
	units    map[string]*unit
	generic  map[string]genericFile
	head     string
	sig      string
	graph    *CodeGraph
	cacheKey string
}

func BuildCodeGraph(ctx context.Context, root string, opts CodeGraphOptions) (*CodeGraph, error) {
	if ctx == nil {
		return nil, errors.New("codegraph: a context is required")
	}
	if strings.TrimSpace(root) == "" {
		return nil, ErrBadRoot
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("codegraph: resolve %s: %w", root, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("codegraph: stat %s: %w", abs, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("codegraph: %s is not a directory", abs)
	}
	sig, head := worktreeSignature(ctx, abs, opts.Env)
	key := cacheKey(abs, opts)
	if graph := cachedGraph(key, sig); graph != nil {
		return graph, nil
	}
	buildMu.Lock()
	defer buildMu.Unlock()
	if graph := cachedGraph(key, sig); graph != nil {
		return graph, nil
	}
	st := &state{root: abs, precise: opts.Precise, env: opts.Env, fset: token.NewFileSet(), units: map[string]*unit{}, generic: map[string]genericFile{}}
	if prev := cachedState(key, head); prev != nil {
		st.fset = prev.fset
		st.units = prev.units
		st.generic = prev.generic
	}
	if err := st.load(ctx); err != nil {
		return nil, err
	}
	graph, err := st.buildGraph()
	if err != nil {
		return nil, err
	}
	st.head = head
	st.sig = sig
	st.graph = graph
	storeState(key, st)
	return graph, nil
}

func (s *state) load(ctx context.Context) error {
	pkgs, err := listPackages(ctx, s.root, s.env)
	if err != nil {
		pkgs, err = walkPackages(s.root)
		if err != nil {
			return err
		}
	}
	seen := make(map[string]bool, len(s.units))
	for _, pkg := range pkgs {
		names := make([]string, 0, len(pkg.GoFiles)+len(pkg.TestGoFiles)+len(pkg.XTestGoFiles))
		names = append(names, pkg.GoFiles...)
		names = append(names, pkg.TestGoFiles...)
		names = append(names, pkg.XTestGoFiles...)
		for _, name := range names {
			abs := filepath.Join(pkg.Dir, name)
			rel, relErr := filepath.Rel(s.root, abs)
			if relErr != nil {
				continue
			}
			rel = filepath.ToSlash(rel)
			if seen[rel] {
				continue
			}
			seen[rel] = true
			if current, ok := s.units[rel]; ok && current.abs == abs && upToDate(current, abs) {
				continue
			}
			parsed, parseErr := parseUnit(s.fset, rel, abs, pkg.ImportPath)
			if parseErr != nil {
				return parseErr
			}
			s.units[rel] = parsed
		}
	}
	for rel := range s.units {
		if !seen[rel] {
			delete(s.units, rel)
		}
	}
	s.generic, _ = indexGeneric(ctx, s.root, s.generic)
	return nil
}

func upToDate(u *unit, abs string) bool {
	info, err := os.Stat(abs)
	if err != nil {
		return false
	}
	return info.Size() == u.size && info.ModTime().UnixNano() == u.modTime
}

func parseUnit(fset *token.FileSet, rel, abs, importPath string) (*unit, error) {
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("codegraph: stat %s: %w", rel, err)
	}
	file, parseErr := parser.ParseFile(fset, abs, nil, parser.SkipObjectResolution)
	if file == nil {
		return nil, fmt.Errorf("codegraph: parse %s: %w", rel, parseErr)
	}
	u := &unit{
		rel:        rel,
		abs:        abs,
		pkg:        importPath,
		importPath: importPath,
		imports:    importsFor(file),
		file:       file,
		size:       info.Size(),
		modTime:    info.ModTime().UnixNano(),
	}
	if file.Name != nil && strings.HasSuffix(file.Name.Name, "_test") {
		u.pkg = importPath + "_test"
	}
	u.decls = declsFor(fset, u)
	u.qualified = qualifiedNamesFor(u)
	u.sites = sitesFor(u)
	return u, nil
}

func importsFor(file *ast.File) map[string]string {
	out := make(map[string]string, len(file.Imports))
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || path == "" {
			continue
		}
		name := ""
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if name == "_" || name == "." {
			continue
		}
		if name == "" {
			name = importBase(path)
		}
		out[name] = path
	}
	return out
}

func importBase(path string) string {
	if idx := strings.LastIndexByte(path, '/'); idx >= 0 {
		path = path[idx+1:]
	}
	if idx := strings.IndexByte(path, '.'); idx > 0 {
		if _, err := strconv.Atoi(path[idx+1:]); err == nil {
			return path[:idx]
		}
	}
	return path
}

func declsFor(fset *token.FileSet, u *unit) []Decl {
	isTest := strings.HasSuffix(u.rel, "_test.go")
	pkgName := ""
	if u.file.Name != nil {
		pkgName = u.file.Name.Name
	}
	var out []Decl
	for _, node := range u.file.Decls {
		switch decl := node.(type) {
		case *ast.FuncDecl:
			if decl.Name == nil {
				continue
			}
			recv := ""
			if decl.Recv != nil && len(decl.Recv.List) > 0 {
				recv = astRecvName(decl.Recv.List[0].Type)
			}
			kind := DeclFunc
			id := u.pkg + "." + decl.Name.Name
			if recv != "" {
				kind = DeclMethod
				id = u.pkg + "." + recv + "." + decl.Name.Name
			}
			out = append(out, Decl{
				ID:      id,
				Pkg:     u.pkg,
				PkgName: pkgName,
				Name:    decl.Name.Name,
				Recv:    recv,
				Kind:    kind,
				File:    u.rel,
				Line:    lineOf(fset, decl.Pos()),
				EndLine: lineOf(fset, decl.End()),
				Test:    isTest && strings.HasPrefix(decl.Name.Name, "Test"),
			})
		case *ast.GenDecl:
			if decl.Tok != token.TYPE {
				continue
			}
			for _, spec := range decl.Specs {
				typed, ok := spec.(*ast.TypeSpec)
				if !ok || typed.Name == nil {
					continue
				}
				out = append(out, Decl{
					ID:      u.pkg + "." + typed.Name.Name,
					Pkg:     u.pkg,
					PkgName: pkgName,
					Name:    typed.Name.Name,
					Kind:    DeclType,
					File:    u.rel,
					Line:    lineOf(fset, typed.Pos()),
					EndLine: lineOf(fset, typed.End()),
				})
			}
		}
	}
	return out
}

func qualifiedNamesFor(u *unit) []qualifiedName {
	pkgName := ""
	if u.file.Name != nil {
		pkgName = u.file.Name.Name
	}
	var out []qualifiedName
	add := func(qual, name string, pkg bool) {
		if qual == "" || name == "" {
			return
		}
		out = append(out, qualifiedName{qual: qual, name: name, pkg: pkg})
	}
	for _, node := range u.file.Decls {
		decl, ok := node.(*ast.GenDecl)
		if !ok {
			continue
		}
		switch decl.Tok {
		case token.CONST, token.VAR:
			for _, spec := range decl.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, name := range value.Names {
					if name != nil {
						add(pkgName, name.Name, true)
					}
				}
			}
		case token.TYPE:
			for _, spec := range decl.Specs {
				typed, ok := spec.(*ast.TypeSpec)
				if !ok || typed.Name == nil {
					continue
				}
				addTypeMembers(typed, typed.Name.Name, add)
			}
		}
	}
	return out
}

func addTypeMembers(typed *ast.TypeSpec, typeName string, add func(string, string, bool)) {
	switch node := typed.Type.(type) {
	case *ast.StructType:
		if node.Fields == nil {
			return
		}
		for _, field := range node.Fields.List {
			if len(field.Names) == 0 {
				add(typeName, embeddedName(field.Type), false)
				continue
			}
			for _, name := range field.Names {
				if name != nil {
					add(typeName, name.Name, false)
				}
			}
		}
	case *ast.InterfaceType:
		if node.Methods == nil {
			return
		}
		for _, method := range node.Methods.List {
			for _, name := range method.Names {
				if name != nil {
					add(typeName, name.Name, false)
				}
			}
		}
	}
}

func embeddedName(expr ast.Expr) string {
	switch node := expr.(type) {
	case *ast.Ident:
		return node.Name
	case *ast.StarExpr:
		return embeddedName(node.X)
	case *ast.ParenExpr:
		return embeddedName(node.X)
	case *ast.IndexExpr:
		return embeddedName(node.X)
	case *ast.IndexListExpr:
		return embeddedName(node.X)
	case *ast.SelectorExpr:
		if node.Sel != nil {
			return node.Sel.Name
		}
	}
	return ""
}

func sitesFor(u *unit) []callSite {
	var out []callSite
	for _, node := range u.file.Decls {
		decl, ok := node.(*ast.FuncDecl)
		if !ok || decl.Body == nil || decl.Name == nil {
			continue
		}
		from := u.pkg + "." + decl.Name.Name
		if decl.Recv != nil && len(decl.Recv.List) > 0 {
			if recv := astRecvName(decl.Recv.List[0].Type); recv != "" {
				from = u.pkg + "." + recv + "." + decl.Name.Name
			}
		}
		ast.Inspect(decl.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			out = append(out, callSite{from: from, pkg: u.pkg, imports: u.imports, call: call})
			return true
		})
	}
	return out
}

func lineOf(fset *token.FileSet, pos token.Pos) int {
	if !pos.IsValid() {
		return 0
	}
	return fset.Position(pos).Line
}

func astRecvName(expr ast.Expr) string {
	switch node := expr.(type) {
	case *ast.Ident:
		return node.Name
	case *ast.StarExpr:
		return astRecvName(node.X)
	case *ast.ParenExpr:
		return astRecvName(node.X)
	case *ast.IndexExpr:
		return astRecvName(node.X)
	case *ast.IndexListExpr:
		return astRecvName(node.X)
	}
	return ""
}

func listPackages(ctx context.Context, root string, env []string) ([]listPackage, error) {
	cmd := exec.CommandContext(ctx, "go", "list", "-json", "./...")
	cmd.Dir = root
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("codegraph: go list: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	dec := json.NewDecoder(&stdout)
	var out []listPackage
	for {
		var pkg listPackage
		if err := dec.Decode(&pkg); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("codegraph: decode go list output: %w", err)
		}
		if pkg.Dir == "" {
			continue
		}
		out = append(out, pkg)
	}
	return out, nil
}

func walkPackages(root string) ([]listPackage, error) {
	dirs := map[string][]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			if path != root && skipWalkDir(entry.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") {
			return nil
		}
		dir := filepath.Dir(path)
		dirs[dir] = append(dirs[dir], entry.Name())
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("codegraph: walk %s: %w", root, err)
	}
	module := modulePath(root)
	dirNames := make([]string, 0, len(dirs))
	for dir := range dirs {
		dirNames = append(dirNames, dir)
	}
	sort.Strings(dirNames)
	out := make([]listPackage, 0, len(dirNames))
	for _, dir := range dirNames {
		rel, relErr := filepath.Rel(root, dir)
		if relErr != nil {
			continue
		}
		rel = filepath.ToSlash(rel)
		pkg := listPackage{Dir: dir, Name: filepath.Base(dir)}
		switch {
		case module != "" && rel == ".":
			pkg.ImportPath = module
		case module != "":
			pkg.ImportPath = module + "/" + rel
		case rel == ".":
			pkg.ImportPath = filepath.Base(root)
		default:
			pkg.ImportPath = rel
		}
		for _, name := range dirs[dir] {
			if strings.HasSuffix(name, "_test.go") {
				pkg.TestGoFiles = append(pkg.TestGoFiles, name)
				continue
			}
			pkg.GoFiles = append(pkg.GoFiles, name)
		}
		out = append(out, pkg)
	}
	return out, nil
}

func modulePath(root string) string {
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "module ") {
			continue
		}
		return strings.TrimSpace(strings.TrimPrefix(line, "module "))
	}
	return ""
}

func skipWalkDir(name string) bool {
	switch name {
	case ".git", ".endmin", "node_modules", "vendor", "dist", "build", "target":
		return true
	}
	return false
}

func (s *state) buildGraph() (*CodeGraph, error) {
	g := &CodeGraph{Root: s.root, Imports: make(map[string]map[string]string, len(s.units))}
	rels := make([]string, 0, len(s.units))
	for rel := range s.units {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		u := s.units[rel]
		g.Decls = append(g.Decls, u.decls...)
		g.qualified = append(g.qualified, u.qualified...)
		g.Imports[rel] = u.imports
	}
	genericNames := make([]string, 0, len(s.generic))
	for rel := range s.generic {
		genericNames = append(genericNames, rel)
	}
	sort.Strings(genericNames)
	for _, rel := range genericNames {
		g.Decls = append(g.Decls, s.generic[rel].decls...)
	}
	g.sort()
	g.indexDecls()
	exact := map[*ast.CallExpr][]string{}
	if s.precise {
		refined, ok := refine(s.fset, s.units)
		if ok {
			exact = refined
			g.Precise = true
		}
	}
	for _, rel := range rels {
		u := s.units[rel]
		for _, site := range u.sites {
			targets := resolveSyntactic(g, site)
			if ids, ok := exact[site.call]; ok {
				var upgraded []CodeEdge
				for _, id := range ids {
					if _, exists := g.byID[id]; exists {
						upgraded = append(upgraded, CodeEdge{To: id, Label: EdgeExact})
					}
				}
				if len(upgraded) > 0 {
					targets = upgraded
				}
			}
			for _, target := range targets {
				g.addEdge(CodeEdge{From: site.from, To: target.To, Label: target.Label})
			}
		}
	}
	resolveGenericRefs(g, s.generic)
	g.sort()
	g.indexEdges()
	return g, nil
}

const maxHeuristicTargets = 8

func resolveGenericRefs(g *CodeGraph, generic map[string]genericFile) {
	rels := make([]string, 0, len(generic))
	for rel := range generic {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	stems := map[string]map[string]bool{}
	for _, rel := range rels {
		family := familyOf(generic[rel].lang)
		if family == "" {
			continue
		}
		if stems[family] == nil {
			stems[family] = map[string]bool{}
		}
		stems[family][stemOf(rel)] = true
	}
	for _, rel := range rels {
		file := generic[rel]
		family := familyOf(file.lang)
		if len(file.refs) == 0 || family == "" {
			continue
		}
		for _, ref := range file.refs {
			idx, ok := enclosingDecl(g, rel, ref.line)
			if !ok {
				continue
			}
			caller := g.Decls[idx]
			callerRecv := callerRecv(g, rel, ref.line)
			class, last := classifyReceiver(g, generic, stems[family], family, ref)
			for _, target := range genericTargets(g, generic, rel, family, ref, class, last, callerRecv, caller) {
				if target.ID == caller.ID && ref.line == caller.Line {
					continue
				}
				g.addEdge(CodeEdge{From: caller.ID, To: target.ID, Label: EdgeHeuristic})
			}
		}
	}
}

func enclosingDecl(g *CodeGraph, file string, line int) (int, bool) {
	best := -1
	bestSpan := 0
	for _, idx := range g.byFile[file] {
		decl := g.Decls[idx]
		if decl.Line > line || decl.EndLine < line {
			continue
		}
		span := decl.EndLine - decl.Line
		if best >= 0 && span >= bestSpan {
			continue
		}
		best = idx
		bestSpan = span
	}
	return best, best >= 0
}

func callerRecv(g *CodeGraph, file string, line int) string {
	best := ""
	bestSpan := -1
	for _, idx := range g.byFile[file] {
		decl := g.Decls[idx]
		if decl.Recv == "" || decl.Line > line || decl.EndLine < line {
			continue
		}
		span := decl.EndLine - decl.Line
		if bestSpan >= 0 && span >= bestSpan {
			continue
		}
		best = decl.Recv
		bestSpan = span
	}
	return best
}

var selfReceivers = map[string]bool{
	"self": true, "this": true, "@": true, "$this": true, "Self": true, "static": true,
}

func classifyReceiver(g *CodeGraph, generic map[string]genericFile, stems map[string]bool, family string, ref tsRef) (string, string) {
	receiver := ref.receiver
	if receiver == "" {
		return "bare", ""
	}
	last := receiver
	if idx := strings.LastIndexByte(receiver, '.'); idx >= 0 {
		last = receiver[idx+1:]
	}
	if selfReceivers[receiver] {
		return "self", last
	}
	for _, idx := range g.byName[strings.ToLower(last)] {
		decl := g.Decls[idx]
		if decl.Name != last || decl.Kind != DeclType || strings.HasSuffix(decl.File, ".go") {
			continue
		}
		if familyOf(generic[decl.File].lang) == family {
			return "type", last
		}
	}
	if stems[last] {
		return "module", last
	}
	return "other", last
}

func stemOf(rel string) string {
	base := filepath.Base(rel)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

func dirOf(rel string) string {
	dir := filepath.ToSlash(filepath.Dir(rel))
	if dir == "." {
		return ""
	}
	return dir
}

func genericTargets(g *CodeGraph, generic map[string]genericFile, file, family string, ref tsRef, class, last, callerRecv string, caller Decl) []Decl {
	base := make([]Decl, 0, len(g.byName[strings.ToLower(ref.name)]))
	for _, idx := range g.byName[strings.ToLower(ref.name)] {
		decl := g.Decls[idx]
		if decl.Name != ref.name || strings.HasSuffix(decl.File, ".go") || !definitionKind(decl.Kind) {
			continue
		}
		if familyOf(generic[decl.File].lang) != family {
			continue
		}
		base = append(base, decl)
	}
	constrain := func(decl Decl) bool {
		switch class {
		case "self":
			return decl.Recv == callerRecv
		case "type":
			return decl.Recv == last
		case "module":
			return stemOf(decl.File) == last
		case "bare":
			return decl.Recv == "" || (callerRecv != "" && decl.Recv == callerRecv)
		case "other":
			return decl.Recv != ""
		}
		return true
	}
	if out := tieredTargets(base, file, caller, constrain); len(out) > 0 {
		return out
	}
	return tieredTargets(base, file, caller, nil)
}

func tieredTargets(base []Decl, file string, caller Decl, constrain func(Decl) bool) []Decl {
	dir := dirOf(file)
	tiers := []func(Decl) bool{
		func(decl Decl) bool { return decl.File == file },
		func(decl Decl) bool { return decl.Pkg == dir },
		func(decl Decl) bool { return caller.PkgName != "" && decl.PkgName == caller.PkgName },
		func(Decl) bool { return true },
	}
	for _, tier := range tiers {
		var out []Decl
		for _, decl := range base {
			if !tier(decl) {
				continue
			}
			if constrain != nil && !constrain(decl) {
				continue
			}
			out = append(out, decl)
			if len(out) >= maxHeuristicTargets {
				break
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func definitionKind(kind string) bool {
	return kind == DeclFunc || kind == DeclMethod || kind == DeclType
}

func resolveSyntactic(g *CodeGraph, site callSite) []CodeEdge {
	sel, ident := calleeParts(site.call.Fun)
	switch {
	case ident != nil:
		id := site.pkg + "." + ident.Name
		if _, ok := g.byID[id]; ok {
			return []CodeEdge{{To: id, Label: EdgeExact}}
		}
	case sel != nil:
		if x, ok := sel.X.(*ast.Ident); ok && sel.Sel != nil {
			if path, ok := site.imports[x.Name]; ok {
				id := path + "." + sel.Sel.Name
				if _, ok := g.byID[id]; ok {
					return []CodeEdge{{To: id, Label: EdgeExact}}
				}
			}
		}
		if sel.Sel == nil {
			return nil
		}
		var out []CodeEdge
		for _, idx := range g.byName[strings.ToLower(sel.Sel.Name)] {
			decl := g.Decls[idx]
			if decl.Kind != DeclMethod || !strings.HasSuffix(decl.File, ".go") {
				continue
			}
			out = append(out, CodeEdge{To: decl.ID, Label: EdgeHeuristic})
			if len(out) >= maxHeuristicTargets {
				break
			}
		}
		return out
	}
	return nil
}

func calleeParts(expr ast.Expr) (*ast.SelectorExpr, *ast.Ident) {
	switch node := expr.(type) {
	case *ast.Ident:
		return nil, node
	case *ast.SelectorExpr:
		return node, nil
	case *ast.ParenExpr:
		return calleeParts(node.X)
	}
	return nil, nil
}

const (
	maxGenericFiles = 4000
	maxGenericBytes = 256 << 10
)

var genericExtensions = map[string]bool{
	".bash": true, ".c": true, ".cc": true, ".cjs": true, ".cpp": true, ".cs": true, ".css": true, ".cxx": true,
	".h": true, ".hpp": true, ".html": true, ".java": true, ".js": true, ".jsx": true, ".kt": true, ".md": true,
	".mjs": true, ".php": true, ".proto": true, ".py": true, ".rb": true, ".rs": true, ".sh": true, ".sql": true,
	".svelte": true, ".swift": true, ".templ": true, ".ts": true, ".tsx": true, ".vue": true,
}

var regexExtensions = map[string]bool{
	".proto": true, ".svelte": true, ".swift": true, ".templ": true, ".vue": true,
}

var genericPatterns = []struct {
	kind string
	re   *regexp.Regexp
}{
	{DeclFunc, regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?(?:async\s+)?function\s+([A-Za-z_$][\w$]*)\s*\(`)},
	{DeclFunc, regexp.MustCompile(`^(?:export\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*=\s*(?:async\s+)?(?:function\b|\([^)]*\)\s*=>|[A-Za-z_$][\w$]*\s*=>)`)},
	{DeclType, regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?(?:abstract\s+)?(?:class|interface|type|enum)\s+([A-Za-z_$][\w$]*)`)},
	{DeclFunc, regexp.MustCompile(`^(?:async\s+)?def\s+(\w+)\s*\(`)},
	{DeclType, regexp.MustCompile(`^class\s+(\w+)`)},
	{DeclFunc, regexp.MustCompile(`^(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?fn\s+(\w+)`)},
	{DeclType, regexp.MustCompile(`^(?:pub(?:\([^)]*\))?\s+)?(?:struct|enum|trait)\s+(\w+)`)},
	{DeclFunc, regexp.MustCompile(`^(?:export\s+)?(?:func|fun)\s+(\w+)`)},
	{DeclType, regexp.MustCompile(`^(?:export\s+)?(?:struct|interface|class|protocol)\s+(\w+)`)},
	{DeclFunc, regexp.MustCompile(`^(?:function\s+)?(\w+)\s*\(\)\s*\{`)},
	{DeclFunc, regexp.MustCompile(`^templ\s+(\w+)`)},
	{DeclType, regexp.MustCompile(`^(?:message|service|enum)\s+(\w+)`)},
	{DeclFunc, regexp.MustCompile(`^rpc\s+(\w+)`)},
}

type genericFile struct {
	decls   []Decl
	refs    []tsRef
	lang    string
	size    int64
	modTime int64
}

func IsSourceFile(name string) bool {
	if genericExtensions[filepath.Ext(name)] || strings.HasSuffix(name, ".go") {
		return true
	}
	switch name {
	case "Dockerfile", "Makefile", "go.mod":
		return true
	}
	return false
}

func indexedFile(rel string) bool {
	ext := filepath.Ext(rel)
	if tsExtensions[ext] != nil {
		return true
	}
	return regexExtensions[ext]
}

func graphInput(name string) bool {
	if strings.HasSuffix(name, ".go") || name == "go.mod" {
		return true
	}
	return indexedFile(name)
}

func indexGeneric(ctx context.Context, root string, prev map[string]genericFile) (map[string]genericFile, int) {
	out := map[string]genericFile{}
	count := 0
	parsed := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			if path != root && skipWalkDir(entry.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if !indexedFile(rel) {
			return nil
		}
		if count >= maxGenericFiles {
			return fs.SkipAll
		}
		if ctx.Err() != nil {
			return fs.SkipAll
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return nil
		}
		if cached, ok := prev[rel]; ok && cached.size == info.Size() && cached.modTime == info.ModTime().UnixNano() {
			out[rel] = cached
			count++
			return nil
		}
		if info.Size() > maxGenericBytes {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		count++
		parsed++
		file := genericFile{size: info.Size(), modTime: info.ModTime().UnixNano()}
		if lang, ok := languageFor(rel); ok {
			file.lang = lang.name
			if result, parseErr := parseSource(ctx, lang, rel, data); parseErr == nil {
				file.decls = declsFromTS(rel, lang.name, result.decls)
				file.refs = result.refs
				out[rel] = file
				return nil
			}
		}
		file.decls = indexRegexFile(rel, data)
		out[rel] = file
		return nil
	})
	if err != nil {
		return out, parsed
	}
	return out, parsed
}

// SplitLines splits text into lines and drops the carriage return Windows
// line endings leave in front of every newline. Declaration patterns are
// anchored and a trailing `\r` would hide the end of the line from them.
func SplitLines(text string) []string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}
	return lines
}

func indexRegexFile(rel string, data []byte) []Decl {
	dir := filepath.ToSlash(filepath.Dir(rel))
	if dir == "." {
		dir = ""
	}
	var decls []Decl
	for i, line := range SplitLines(string(data)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "#") {
			continue
		}
		for _, pattern := range genericPatterns {
			match := pattern.re.FindStringSubmatch(line)
			if match == nil {
				continue
			}
			number := i + 1
			decls = append(decls, Decl{
				ID:      rel + ":" + strconv.Itoa(number),
				Pkg:     dir,
				Name:    match[1],
				Kind:    pattern.kind,
				File:    rel,
				Line:    number,
				EndLine: number,
				Test:    isTestDecl(rel, match[1], "", false),
			})
			break
		}
	}
	return decls
}
