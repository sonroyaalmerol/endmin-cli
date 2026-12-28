package codegraph

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/transaction"
)

type indexedFile struct {
	path    string
	dir     string
	pkg     string
	imports []string
}

func (f indexedFile) test() bool { return strings.HasSuffix(f.path, "_test.go") }

// goIndex holds the imports of every Go file below root, whatever its build
// constraints, so that a move also reaches files other platforms compile.
type goIndex struct {
	root  string
	paths map[string]string
	names map[string]string
	files []indexedFile
}

func indexGo(ctx context.Context, root string) (*goIndex, error) {
	index := &goIndex{root: root, paths: map[string]string{}, names: map[string]string{}}
	err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err := errors.Join(err, ctx.Err()); err != nil {
			return err
		}
		name := entry.Name()
		hidden := strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
		if entry.IsDir() {
			if file != root && (hidden || name == "testdata" || name == "vendor" || name == "node_modules") {
				return fs.SkipDir
			}
			return index.enter(file)
		}
		if hidden || !strings.HasSuffix(name, ".go") || !entry.Type().IsRegular() || index.paths[filepath.Dir(file)] == "" {
			return nil
		}
		return index.add(file)
	})
	return index, err
}

func (x *goIndex) enter(dir string) error {
	source, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err == nil {
		x.paths[dir] = modfile.ModulePath(source)
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if above := x.paths[filepath.Dir(dir)]; above != "" && dir != x.root {
		x.paths[dir] = path.Join(above, filepath.Base(dir))
	}
	return nil
}

func (x *goIndex) add(file string) error {
	tree, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly|parser.SkipObjectResolution)
	if err != nil {
		return fmt.Errorf("cannot tell what this file imports: %w", err)
	}
	made := indexedFile{path: file, dir: filepath.Dir(file), pkg: tree.Name.Name, imports: importPaths(tree)}
	x.files = append(x.files, made)
	at := x.paths[made.dir]
	if known := x.names[at]; !made.test() && (known == "" || known == "main") {
		x.names[at] = made.pkg
	}
	return nil
}

func importPaths(tree *ast.File) []string {
	paths := make([]string, 0, len(tree.Imports))
	for _, spec := range tree.Imports {
		paths = append(paths, importPathOf(spec))
	}
	return paths
}

func importPathOf(spec *ast.ImportSpec) string {
	unquoted, err := strconv.Unquote(spec.Path.Value)
	if err != nil {
		return spec.Path.Value
	}
	return unquoted
}

func (x *goIndex) localName(spec *ast.ImportSpec) string {
	if spec.Name != nil {
		return spec.Name.Name
	}
	at := importPathOf(spec)
	if name := x.names[at]; name != "" {
		return name
	}
	return path.Base(at)
}

// Import gives the type checker the name of a workspace package without its
// contents. Any other import fails, and the checker assumes a name for it.
func (x *goIndex) Import(at string) (*types.Package, error) {
	name := x.names[at]
	if name == "" {
		return nil, fmt.Errorf("%s is not in the workspace", at)
	}
	pkg := types.NewPackage(at, name)
	pkg.MarkComplete()
	return pkg, nil
}

type importGraph struct {
	built  map[string][]string
	tested map[string][]string
}

func (x *goIndex) graph(changed map[string]*ast.File) importGraph {
	g := importGraph{built: map[string][]string{}, tested: map[string][]string{}}
	for _, file := range x.files {
		at := x.paths[file.dir]
		if file.pkg != x.names[at] {
			continue
		}
		imports := file.imports
		if tree := changed[file.path]; tree != nil {
			imports = importPaths(tree)
		}
		if file.test() {
			g.tested[at] = append(g.tested[at], imports...)
		} else {
			g.built[at] = append(g.built[at], imports...)
		}
	}
	return g
}

func (g importGraph) cycle(at string) []string {
	from := map[string]string{}
	queue := []string{}
	visit := func(by string, imports []string) {
		for _, next := range imports {
			if _, seen := from[next]; !seen {
				from[next] = by
				queue = append(queue, next)
			}
		}
	}
	visit(at, g.built[at])
	visit(at, g.tested[at])
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		if next != at {
			visit(next, g.built[next])
			continue
		}
		chain := []string{at}
		for by := from[at]; by != at; by = from[by] {
			chain = append(chain, by)
		}
		chain = append(chain, at)
		slices.Reverse(chain)
		return chain
	}
	return nil
}

func (x *goIndex) newCycle(changed map[string]*ast.File) []string {
	before, after := x.graph(nil), x.graph(changed)
	for _, at := range slices.Sorted(maps.Keys(x.names)) {
		if chain := after.cycle(at); chain != nil && before.cycle(at) == nil {
			return chain
		}
	}
	return nil
}

func mayImport(importer, imported string) bool {
	parts := strings.Split(imported, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] == "internal" {
			parent := strings.Join(parts[:i], "/")
			return parent == "" || importer == parent || strings.HasPrefix(importer, parent+"/")
		}
	}
	return true
}

type splice struct {
	span
	text string
}

type typedFile struct {
	*transaction.File
	tree    *ast.File
	splices []splice
	added   map[string]string
}

func (f *typedFile) render(within span) string {
	var out base.TextBuffer
	at := within.lo
	slices.SortFunc(f.splices, func(a, b splice) int { return a.lo - b.lo })
	for _, one := range f.splices {
		if one.lo < within.lo || one.hi > within.hi {
			continue
		}
		out.Add(f.Before[at:one.lo])
		out.Add(one.text)
		at = one.hi
	}
	out.Add(f.Before[at:within.hi])
	return out.String()
}

type typedPackage struct {
	path  string
	set   *token.FileSet
	files []*typedFile
	scope *types.Scope
	info  types.Info
}

// load type-checks one package without what it imports. Names the checker
// cannot resolve stay out of info.
func (x *goIndex) load(dir, name string) (*typedPackage, error) {
	pkg := &typedPackage{path: x.paths[dir], set: token.NewFileSet(), info: types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}}
	var trees []*ast.File
	for _, file := range x.files {
		if file.dir != dir || file.pkg != name {
			continue
		}
		opened, err := transaction.Open(file.path, shownPath(x.root, file.path))
		if err != nil {
			return nil, err
		}
		tree, err := parser.ParseFile(pkg.set, file.path, opened.Before, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		pkg.files = append(pkg.files, &typedFile{File: opened, tree: tree, added: map[string]string{}})
		trees = append(trees, tree)
	}
	config := types.Config{Importer: x, Error: func(error) {}, FakeImportC: true}
	checked, err := config.Check(pkg.path, pkg.set, trees, &pkg.info)
	if checked == nil {
		return nil, err
	}
	pkg.scope = checked.Scope()
	return pkg, nil
}

func (p *typedPackage) offset(at token.Pos) int { return p.set.PositionFor(at, false).Offset }

func (p *typedPackage) file(name string) *typedFile {
	for _, file := range p.files {
		if file.Path == name {
			return file
		}
	}
	return nil
}

func isMember(obj types.Object) bool {
	switch o := obj.(type) {
	case *types.Var:
		return o.IsField()
	case *types.Func:
		return o.Signature().Recv() != nil
	}
	return false
}

// shadows reports whether name means a local declaration at a position, and so
// neither an import nor a declaration of the package.
func (p *typedPackage) shadows(at token.Pos, name string) bool {
	inner := p.scope.Innermost(at)
	if inner == nil {
		return false
	}
	scope, obj := inner.LookupParent(name, at)
	_, imported := obj.(*types.PkgName)
	return obj != nil && !imported && scope != p.scope && scope != types.Universe
}
