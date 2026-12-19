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
	rel       string
	abs       string
	pkg       string
	imports   map[string]string
	decls     []Decl
	qualified []qualifiedName
	sites     []callSite
}

type qualifiedName struct {
	qual string
	name string
	pkg  bool
}

type sitePos struct {
	rel       string
	line, col int
}

type calleeKind uint8

const (
	calleeIdent calleeKind = iota + 1
	calleeImportSelector
	calleePlainSelector
)

type callSite struct {
	from      string
	pos       sitePos
	callee    calleeKind
	qualifier string
	name      string
}

type state struct {
	root    string
	precise bool
	env     []string
	units   map[string]*unit
	generic map[string]genericFile
	src     []byte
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
	sig := worktreeSignature(ctx, abs, opts.Env)
	key := cacheKey(abs, opts)
	if graph := cachedGraph(key, sig); graph != nil {
		return graph, nil
	}
	buildMu.Lock()
	defer buildMu.Unlock()
	if graph := cachedGraph(key, sig); graph != nil {
		return graph, nil
	}
	st := &state{root: abs, precise: opts.Precise, env: opts.Env, units: map[string]*unit{}, generic: map[string]genericFile{}}
	if err := st.load(ctx); err != nil {
		return nil, err
	}
	st.generic, _ = indexGeneric(ctx, abs, nil)
	graph, err := st.buildGraph()
	if err != nil {
		return nil, err
	}
	storeGraph(key, sig, graph)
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
			parsed, parseErr := parseUnit(rel, abs, pkg.ImportPath, &s.src)
			if parseErr != nil {
				return parseErr
			}
			s.units[rel] = parsed
		}
	}
	return nil
}

func parseUnit(rel, abs, importPath string, scratch *[]byte) (*unit, error) {
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("codegraph: stat %s: %w", rel, err)
	}
	src, err := readInto(abs, info.Size(), scratch)
	if err != nil {
		return nil, fmt.Errorf("codegraph: parse %s: %w", rel, err)
	}
	fset := token.NewFileSet()
	file, parseErr := parser.ParseFile(fset, abs, src, parser.SkipObjectResolution)
	if file == nil {
		return nil, fmt.Errorf("codegraph: parse %s: %w", rel, parseErr)
	}
	u := &unit{
		rel:     rel,
		abs:     abs,
		pkg:     importPath,
		imports: importsFor(file),
	}
	if file.Name != nil && strings.HasSuffix(file.Name.Name, "_test") {
		u.pkg = importPath + "_test"
	}
	u.decls = declsFor(fset, u, file)
	u.qualified = qualifiedNamesFor(u, file)
	u.sites = sitesFor(file, fset, u)
	return u, nil
}

func readInto(path string, size int64, scratch *[]byte) ([]byte, error) {
	buf := *scratch
	if int64(cap(buf)) < size {
		buf = make([]byte, size)
	} else {
		buf = buf[:size]
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	n, readErr := io.ReadFull(f, buf)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return nil, errors.Join(readErr, f.Close())
	}
	buf = buf[:n]
	if readErr == nil {
		var rest [4096]byte
		for {
			m, e := f.Read(rest[:])
			buf = append(buf, rest[:m]...)
			if e != nil {
				if !errors.Is(e, io.EOF) {
					return nil, errors.Join(e, f.Close())
				}
				break
			}
		}
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	*scratch = buf
	return buf, nil
}

func readSourceFile(abs string, scratch *[]byte) ([]byte, error) {
	info, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	return readInto(abs, info.Size(), scratch)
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

func declsFor(fset *token.FileSet, u *unit, file *ast.File) []Decl {
	isTest := strings.HasSuffix(u.rel, "_test.go")
	pkgName := ""
	if file.Name != nil {
		pkgName = file.Name.Name
	}
	var out []Decl
	for _, node := range file.Decls {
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

func qualifiedNamesFor(u *unit, file *ast.File) []qualifiedName {
	pkgName := ""
	if file.Name != nil {
		pkgName = file.Name.Name
	}
	var out []qualifiedName
	add := func(qual, name string, pkg bool) {
		if qual == "" || name == "" {
			return
		}
		out = append(out, qualifiedName{qual: qual, name: name, pkg: pkg})
	}
	for _, node := range file.Decls {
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

func sitesFor(file *ast.File, fset *token.FileSet, u *unit) []callSite {
	var out []callSite
	for _, node := range file.Decls {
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
			kind, qualifier, name, ok := siteCallee(u, call.Fun)
			if !ok {
				return true
			}
			pos := fset.Position(call.Pos())
			out = append(out, callSite{
				from:      from,
				pos:       sitePos{rel: u.rel, line: pos.Line, col: pos.Column},
				callee:    kind,
				qualifier: qualifier,
				name:      name,
			})
			return true
		})
	}
	return out
}

func siteCallee(u *unit, expr ast.Expr) (calleeKind, string, string, bool) {
	switch node := expr.(type) {
	case *ast.Ident:
		return calleeIdent, u.pkg, node.Name, true
	case *ast.SelectorExpr:
		if node.Sel == nil {
			return 0, "", "", false
		}
		if x, ok := node.X.(*ast.Ident); ok {
			if path, ok := u.imports[x.Name]; ok {
				return calleeImportSelector, path, node.Sel.Name, true
			}
		}
		return calleePlainSelector, "", node.Sel.Name, true
	case *ast.ParenExpr:
		return siteCallee(u, node.X)
	}
	return 0, "", "", false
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
	qualified := make([]qualifiedName, 0, len(s.units))
	for _, rel := range rels {
		u := s.units[rel]
		g.Decls = append(g.Decls, u.decls...)
		qualified = append(qualified, u.qualified...)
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
	g.indexDecls(qualified)
	exact := map[sitePos][]string{}
	if s.precise {
		refined, ok := refine(s.units)
		if ok {
			exact = refined
			g.Precise = true
		}
	}
	var edges edgeCollector
	for _, rel := range rels {
		for _, site := range s.units[rel].sites {
			edges.addSite(g, site, exact)
		}
	}
	resolveGenericRefs(g, &edges, s.generic)
	g.Edges = edges.materialize(g.Decls)
	g.sort()
	g.indexEdges()
	return g, nil
}

const maxHeuristicTargets = 8

func resolveGenericRefs(g *CodeGraph, edges *edgeCollector, generic map[string]genericFile) {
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
				to, ok := g.byID[target.ID]
				if !ok {
					continue
				}
				edges.add(idx, to, edgeLabelHeuristic)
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

func (c *edgeCollector) addSite(g *CodeGraph, site callSite, exact map[sitePos][]string) {
	from, ok := g.byID[site.from]
	if !ok {
		return
	}
	targets := resolveSyntactic(g, site)
	if ids, ok := exact[site.pos]; ok {
		if upgraded := exactTargets(g, ids); len(upgraded) > 0 {
			targets = upgraded
		}
	}
	for _, target := range targets {
		c.add(from, target.idx, target.label)
	}
}

func exactTargets(g *CodeGraph, ids []string) []edgeTarget {
	var out []edgeTarget
	for _, id := range ids {
		if idx, ok := g.byID[id]; ok {
			out = append(out, edgeTarget{idx: idx, label: edgeLabelExact})
		}
	}
	return out
}

type edgeTarget struct {
	idx   int
	label uint8
}

func resolveSyntactic(g *CodeGraph, site callSite) []edgeTarget {
	switch site.callee {
	case calleeIdent:
		id := site.qualifier + "." + site.name
		if idx, ok := g.byID[id]; ok {
			return []edgeTarget{{idx: idx, label: edgeLabelExact}}
		}
		return nil
	case calleeImportSelector:
		id := site.qualifier + "." + site.name
		if idx, ok := g.byID[id]; ok {
			return []edgeTarget{{idx: idx, label: edgeLabelExact}}
		}
	case calleePlainSelector:
	default:
		return nil
	}
	var out []edgeTarget
	for _, idx := range g.byName[strings.ToLower(site.name)] {
		decl := g.Decls[idx]
		if decl.Kind != DeclMethod || !strings.HasSuffix(decl.File, ".go") {
			continue
		}
		out = append(out, edgeTarget{idx: idx, label: edgeLabelHeuristic})
		if len(out) >= maxHeuristicTargets {
			break
		}
	}
	return out
}

func callSelector(expr ast.Expr) *ast.SelectorExpr {
	switch node := expr.(type) {
	case *ast.SelectorExpr:
		return node
	case *ast.ParenExpr:
		return callSelector(node.X)
	}
	return nil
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

type pendingGeneric struct {
	rel     string
	path    string
	size    int64
	modTime int64
}

func indexGeneric(ctx context.Context, root string, prev map[string]genericFile) (map[string]genericFile, int) {
	out := map[string]genericFile{}
	count := 0
	parsed := 0
	var pendingByLang map[*language][]pendingGeneric
	var pendingRegex []pendingGeneric
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			if path != root && (skipWalkDir(entry.Name()) || entry.Name() == "testdata") {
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
		lang, _ := languageFor(rel)
		pending := pendingGeneric{rel: rel, path: path, size: info.Size(), modTime: info.ModTime().UnixNano()}
		if lang == nil {
			pendingRegex = append(pendingRegex, pending)
		} else {
			if pendingByLang == nil {
				pendingByLang = map[*language][]pendingGeneric{}
			}
			pendingByLang[lang] = append(pendingByLang[lang], pending)
		}
		count++
		return nil
	})
	if err != nil {
		return out, parsed
	}
	var scratch []byte
	langs := make([]*language, 0, len(pendingByLang))
	for lang := range pendingByLang {
		langs = append(langs, lang)
	}
	sort.Slice(langs, func(i, j int) bool {
		return langs[i].name < langs[j].name
	})
	for _, lang := range langs {
		handle, openErr := lang.open()
		for _, pending := range pendingByLang[lang] {
			data, readErr := readSourceFile(pending.path, &scratch)
			if readErr != nil {
				continue
			}
			parsed++
			file := genericFile{size: pending.size, modTime: pending.modTime, lang: lang.name}
			if openErr == nil {
				if result, parseErr := parseSource(ctx, lang, handle, pending.rel, data); parseErr == nil {
					file.decls = declsFromTS(pending.rel, lang.name, result.decls)
					file.refs = result.refs
					out[pending.rel] = file
					continue
				}
			}
			file.decls = indexRegexFile(pending.rel, data)
			out[pending.rel] = file
		}
		handle.close()
	}
	for _, pending := range pendingRegex {
		data, readErr := readSourceFile(pending.path, &scratch)
		if readErr != nil {
			continue
		}
		parsed++
		out[pending.rel] = genericFile{
			decls:   indexRegexFile(pending.rel, data),
			size:    pending.size,
			modTime: pending.modTime,
		}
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
	number := 0
	for start := 0; ; {
		number++
		end := bytes.IndexByte(data[start:], '\n')
		var line []byte
		if end < 0 {
			line = data[start:]
		} else {
			line = data[start : start+end]
		}
		if n := len(line); n > 0 && line[n-1] == '\r' {
			line = line[:n-1]
		}
		line = bytes.TrimSpace(line)
		if len(line) > 0 && line[0] != '#' && !(line[0] == '/' && len(line) > 1 && line[1] == '/') {
			for _, pattern := range genericPatterns {
				match := pattern.re.FindSubmatch(line)
				if match == nil {
					continue
				}
				name := string(match[1])
				decls = append(decls, Decl{
					ID:      rel + ":" + strconv.Itoa(number),
					Pkg:     dir,
					Name:    name,
					Kind:    pattern.kind,
					File:    rel,
					Line:    number,
					EndLine: number,
					Test:    isTestDecl(rel, name, "", false),
				})
				break
			}
		}
		if end < 0 {
			break
		}
		start += end + 1
	}
	return decls
}
