package codegraph

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/ast/astutil"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

type packageMove struct {
	index    *goIndex
	name     string
	from, to *typedPackage
	dst      *typedFile
	moved    map[string][]span
	callers  []*typedPackage
}

func moveAcross(ctx context.Context, root string, src, dst *goFile, decl ast.Decl) ([]*goFile, error) {
	if strings.HasSuffix(src.Path, "_test.go") {
		return nil, errors.New("a test declaration moves only within its package")
	}
	var name string
	var isType bool
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if d.Recv != nil {
			return nil, errors.New("a method leaves its package only with its type; move the type")
		}
		name = d.Name.Name
	case *ast.GenDecl:
		name, isType = d.Specs[0].(*ast.TypeSpec).Name.Name, true
	}
	index, err := indexGo(ctx, root)
	if err != nil {
		return nil, err
	}
	fromDir, toDir := filepath.Dir(src.Path), filepath.Dir(dst.Path)
	if index.paths[fromDir] == "" || index.paths[toDir] == "" {
		return nil, errors.New("both packages need a go.mod within the workspace")
	}
	m := &packageMove{index: index, name: name, moved: map[string][]span{}}
	if m.from, err = index.load(fromDir, src.tree.Name.Name); err != nil {
		return nil, err
	}
	if m.to, err = index.load(toDir, dst.tree.Name.Name); err != nil {
		return nil, err
	}
	m.dst = m.to.file(dst.Path)
	if m.dst == nil || m.from.file(src.Path) == nil {
		return nil, errors.New("choose files the go command builds")
	}
	if m.to.scope.Lookup(name) != nil || types.Universe.Lookup(name) != nil {
		return nil, fmt.Errorf("%s already means something in %s", name, m.to.path)
	}
	at, err := src.span(decl)
	if err != nil {
		return nil, err
	}
	m.moved[src.Path] = []span{at}
	sources := []*goFile{src}
	if isType {
		if sources, err = m.takeMethods(root, src); err != nil {
			return nil, err
		}
	}
	for _, step := range []func(context.Context) error{m.qualifyMoved, m.keepMembers, m.qualifyLeft, m.updateCallers} {
		if err := step(ctx); err != nil {
			return nil, err
		}
	}
	return m.assemble(root, sources, dst)
}

func receiverName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) != 1 {
		return ""
	}
	at := ast.Unparen(fn.Recv.List[0].Type)
	if star, ok := at.(*ast.StarExpr); ok {
		at = ast.Unparen(star.X)
	}
	switch generic := at.(type) {
	case *ast.IndexExpr:
		at = generic.X
	case *ast.IndexListExpr:
		at = generic.X
	}
	if id, ok := at.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func (m *packageMove) takeMethods(root string, src *goFile) ([]*goFile, error) {
	sources := []*goFile{src}
	for _, file := range m.from.files {
		owns := func(decl ast.Decl) bool {
			fn, ok := decl.(*ast.FuncDecl)
			return ok && receiverName(fn) == m.name
		}
		if !slices.ContainsFunc(file.tree.Decls, owns) {
			continue
		}
		if strings.HasSuffix(file.Path, "_test.go") {
			return nil, fmt.Errorf("%s declares a method of %s for tests", file.Shown, m.name)
		}
		opened := src
		if file.Path != src.Path {
			var err error
			if opened, err = openGo(root, file.Path); err != nil {
				return nil, fmt.Errorf("%s has methods of %s: %w", file.Shown, m.name, err)
			}
			sources = append(sources, opened)
		}
		for _, decl := range opened.tree.Decls {
			if !owns(decl) {
				continue
			}
			if decl.(*ast.FuncDecl).Body == nil {
				return nil, fmt.Errorf("%s has a method of %s without a body", file.Shown, m.name)
			}
			at, err := opened.span(decl)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", file.Shown, err)
			}
			m.moved[file.Path] = append(m.moved[file.Path], at)
		}
	}
	return sources, nil
}

func (m *packageMove) moves(at token.Pos) bool {
	place := m.from.set.PositionFor(at, false)
	return slices.ContainsFunc(m.moved[place.Filename], func(one span) bool { return one.lo <= place.Offset && place.Offset < one.hi })
}

func (m *packageMove) movedDecls(file *typedFile) []ast.Decl {
	return slices.DeleteFunc(slices.Clone(file.tree.Decls), func(decl ast.Decl) bool { return !m.moves(decl.Pos()) })
}

// qualifier returns the name file knows the package at path by, noting an
// import to add when it has none.
func (m *packageMove) qualifier(pkg *typedPackage, file *typedFile, at string) (string, error) {
	if local := file.added[at]; local != "" {
		return local, nil
	}
	name := m.index.names[at]
	taken := pkg.scope.Lookup(name) != nil
	for _, spec := range file.tree.Imports {
		local := m.index.localName(spec)
		if importPathOf(spec) == at && local != "_" && local != "." {
			return local, nil
		}
		taken = taken || local == name
	}
	switch {
	case name == "main":
		return "", fmt.Errorf("%s would have to import %s, a main package", file.Shown, at)
	case !mayImport(pkg.path, at):
		return "", fmt.Errorf("%s may not import the internal package %s", file.Shown, at)
	case taken:
		return "", fmt.Errorf("%s uses the name %s for something other than %s", file.Shown, name, at)
	}
	file.added[at] = name
	return name, nil
}

func (m *packageMove) shadowed(pkg *typedPackage, file *typedFile, at token.Pos, name string) error {
	if !pkg.shadows(at, name) {
		return nil
	}
	return fmt.Errorf("%s:%d uses the name %s for something else", file.Shown, pkg.set.PositionFor(at, false).Line, name)
}

func (m *packageMove) qualifyMoved(context.Context) error {
	for _, file := range m.from.files {
		for _, decl := range m.movedDecls(file) {
			if err := m.qualifyDecl(file, decl); err != nil {
				return fmt.Errorf("%s cannot leave %s: %w", m.name, m.from.path, err)
			}
		}
	}
	return nil
}

func (m *packageMove) qualifyDecl(file *typedFile, decl ast.Decl) error {
	info, own := m.from.info, m.from.scope.Lookup(m.name)
	for node := range ast.Preorder(decl) {
		if sel, ok := node.(*ast.SelectorExpr); ok {
			id, ok := sel.X.(*ast.Ident)
			if !ok {
				continue
			}
			if pkg, ok := info.Uses[id].(*types.PkgName); ok && pkg.Imported().Path() == m.to.path {
				if err := m.shadowed(m.from, file, sel.Pos(), sel.Sel.Name); err != nil {
					return err
				}
				file.splices = append(file.splices, splice{span: span{m.from.offset(sel.Pos()), m.from.offset(sel.Sel.Pos())}})
			}
			continue
		}
		id, ok := node.(*ast.Ident)
		if !ok {
			continue
		}
		obj := info.Uses[id]
		switch {
		case obj == nil || obj == own:
		case obj.Parent() == types.Universe && m.to.scope.Lookup(id.Name) != nil:
			return fmt.Errorf("%s has another meaning in %s", id.Name, m.to.path)
		case obj.Parent() == m.from.scope:
			if !obj.Exported() {
				return fmt.Errorf("it uses %s, which is not exported", id.Name)
			}
			local, err := m.qualifier(m.to, m.dst, m.from.path)
			if err != nil {
				return err
			}
			if err := m.shadowed(m.from, file, id.Pos(), local); err != nil {
				return err
			}
			at := m.from.offset(id.Pos())
			file.splices = append(file.splices, splice{span{at, at}, local + "."})
		}
	}
	return nil
}

// keepMembers refuses a move that would separate an unexported field or method
// from code that uses it. A selector the checker could not resolve counts only
// if its name exists on one side alone.
func (m *packageMove) keepMembers(context.Context) error {
	const inside, outside = 1, 2
	side := func(at token.Pos) int {
		if m.moves(at) {
			return inside
		}
		return outside
	}
	members := map[string]int{}
	for _, obj := range m.from.info.Defs {
		if obj != nil && isMember(obj) && !obj.Exported() {
			members[obj.Name()] |= side(obj.Pos())
		}
	}
	for _, file := range m.from.files {
		for node := range ast.Preorder(file.tree) {
			var id *ast.Ident
			switch n := node.(type) {
			case *ast.SelectorExpr:
				id = n.Sel
			case *ast.KeyValueExpr:
				id, _ = n.Key.(*ast.Ident)
			}
			if id == nil || id.IsExported() || members[id.Name] == 0 {
				continue
			}
			owner := members[id.Name]
			if obj := m.from.info.Uses[id]; obj != nil {
				if !isMember(obj) {
					continue
				}
				owner = side(obj.Pos())
			} else if _, key := node.(*ast.KeyValueExpr); key {
				continue
			}
			if owner&side(id.Pos()) == 0 {
				return fmt.Errorf("%s:%d uses %s, which is not exported and would be in another package", file.Shown, m.from.set.PositionFor(id.Pos(), false).Line, id.Name)
			}
		}
	}
	return nil
}

func (m *packageMove) qualifyLeft(context.Context) error {
	own := m.from.scope.Lookup(m.name)
	for _, file := range m.from.files {
		for node := range ast.Preorder(file.tree) {
			id, ok := node.(*ast.Ident)
			if !ok || m.from.info.Uses[id] != own || m.moves(id.Pos()) {
				continue
			}
			if !own.Exported() {
				return fmt.Errorf("%s still uses %s; rename it to an exported name first", file.Shown, m.name)
			}
			if ast.IsGenerated(file.tree) {
				return fmt.Errorf("%s is generated and uses %s", file.Shown, m.name)
			}
			local, err := m.qualifier(m.from, file, m.to.path)
			if err != nil {
				return err
			}
			if err := m.shadowed(m.from, file, id.Pos(), local); err != nil {
				return err
			}
			at := m.from.offset(id.Pos())
			file.splices = append(file.splices, splice{span{at, at}, local + "."})
		}
	}
	return nil
}

func (m *packageMove) updateCallers(ctx context.Context) error {
	type group struct{ dir, name string }
	loaded := map[group]*typedPackage{}
	for _, file := range m.index.files {
		if !slices.Contains(file.imports, m.from.path) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		pkg := m.to
		if m.to.file(file.path) == nil {
			key := group{file.dir, file.pkg}
			if loaded[key] == nil {
				made, err := m.index.load(file.dir, file.pkg)
				if err != nil {
					return err
				}
				loaded[key] = made
				m.callers = append(m.callers, made)
			}
			pkg = loaded[key]
		}
		if err := m.updateCaller(pkg, pkg.file(file.path)); err != nil {
			return err
		}
	}
	return nil
}

func (m *packageMove) updateCaller(pkg *typedPackage, file *typedFile) error {
	known := ""
	for _, spec := range file.tree.Imports {
		if importPathOf(spec) != m.from.path {
			continue
		}
		switch local := m.index.localName(spec); local {
		case ".":
			return fmt.Errorf("%s imports %s with a dot", file.Shown, m.from.path)
		case "_":
		default:
			known = local
		}
	}
	for node := range ast.Preorder(file.tree) {
		sel, ok := node.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != m.name {
			continue
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			continue
		}
		used := pkg.info.Uses[id]
		if name, ok := used.(*types.PkgName); ok && name.Imported().Path() != m.from.path || !ok && used != nil || used == nil && id.Name != known {
			continue
		}
		if used == nil && pkg.shadows(id.Pos(), known) {
			return fmt.Errorf("%s:%d: cannot tell what %s is", file.Shown, pkg.set.PositionFor(id.Pos(), false).Line, id.Name)
		}
		if ast.IsGenerated(file.tree) {
			return fmt.Errorf("%s is generated and uses %s", file.Shown, m.name)
		}
		prefix, bare := "", m.name
		if pkg != m.to {
			local, err := m.qualifier(pkg, file, m.to.path)
			if err != nil {
				return err
			}
			prefix, bare = local+".", local
		}
		if err := m.shadowed(pkg, file, id.Pos(), bare); err != nil {
			return err
		}
		file.splices = append(file.splices, splice{span{pkg.offset(sel.Pos()), pkg.offset(sel.Sel.Pos())}, prefix})
	}
	return nil
}

func (m *packageMove) assemble(root string, sources []*goFile, dst *goFile) ([]*goFile, error) {
	dst.After = m.dst.render(span{0, len(m.dst.Before)})
	for _, src := range sources {
		if err := m.carry(src, dst); err != nil {
			return nil, err
		}
	}
	if err := m.settleImports(m.dst, dst); err != nil {
		return nil, err
	}
	for _, spec := range dst.tree.Imports {
		at, local := importPathOf(spec), m.index.localName(spec)
		if m.to.scope.Lookup(local) != nil {
			return nil, fmt.Errorf("%s already declares %s, the name of an import the move needs", m.to.path, local)
		}
		if !mayImport(m.to.path, at) {
			return nil, fmt.Errorf("%s may not import the internal package %s", m.to.path, at)
		}
	}
	files := append(slices.Clone(sources), dst)
	for _, pkg := range append([]*typedPackage{m.from, m.to}, m.callers...) {
		for _, file := range pkg.files {
			done := slices.ContainsFunc(files, func(f *goFile) bool { return f.Path == file.Path })
			if done || len(file.splices) == 0 {
				continue
			}
			made := &goFile{File: file.File, set: token.NewFileSet()}
			if err := made.reparse(file.render(span{0, len(file.Before)})); err != nil {
				return nil, err
			}
			if err := m.settleImports(file, made); err != nil {
				return nil, err
			}
			files = append(files, made)
		}
	}
	if len(files) > maxRenameFiles {
		return nil, fmt.Errorf("the move touches %d files, more than the %d it may", len(files), maxRenameFiles)
	}
	changed := make(map[string]*ast.File, len(files))
	for _, file := range files {
		changed[file.Path] = file.tree
	}
	if chain := m.index.newCycle(changed); chain != nil {
		return nil, fmt.Errorf("the move would make an import cycle: %s", strings.Join(chain, " imports "))
	}
	return files, nil
}

func (m *packageMove) carry(src, dst *goFile) error {
	file := m.from.file(src.Path)
	var left, moved base.TextBuffer
	at := 0
	spans := m.moved[src.Path]
	for _, one := range slices.SortedFunc(slices.Values(spans), func(a, b span) int { return a.lo - b.lo }) {
		left.Add(file.render(span{at, one.lo}))
		at = one.hi
	}
	left.Add(file.render(span{at, len(file.Before)}))
	for _, one := range spans {
		moved.Add("\n\n" + file.render(one))
	}
	if err := src.reparse(left.String()); err != nil {
		return err
	}
	if err := m.settleImports(file, src); err != nil {
		return err
	}
	if err := dst.reparse(dst.After + moved.String() + "\n"); err != nil {
		return err
	}
	if err := moveImports(src, dst, len(spans)); err != nil {
		return err
	}
	return dst.print()
}

// settleImports adds the imports the splices of file need to its new source,
// and drops those of the two packages that they left without a use.
func (m *packageMove) settleImports(file *typedFile, made *goFile) error {
	for at, local := range file.added {
		alias := local
		if path.Base(at) == local {
			alias = ""
		}
		if !astutil.AddNamedImport(made.set, made.tree, alias, at) {
			return fmt.Errorf("%s: could not add %q", file.Shown, at)
		}
	}
	used := selectors(made.tree)
	for _, spec := range slices.Clone(made.tree.Imports) {
		at, local, alias := importPathOf(spec), m.index.localName(spec), ""
		if at != m.from.path && at != m.to.path || local == "_" || local == "." || used[local] {
			continue
		}
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		if !astutil.DeleteNamedImport(made.set, made.tree, alias, at) {
			return fmt.Errorf("%s: could not remove %q", file.Shown, at)
		}
	}
	return nil
}
