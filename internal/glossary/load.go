package glossary

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/packages"
)

// view is the code as one system and one set of build tags see it, with its
// types. A file for Windows is only in the view of Windows.
type view struct {
	name     string
	packages []*packages.Package
	// order gives each identifier of the project's files its place in its
	// file, in the order of the text, which no renaming changes.
	order map[token.Pos]place
}

type place struct {
	file string // from the root, with slashes
	n    int
}

const loadMode = packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo |
	packages.NeedImports | packages.NeedDeps | packages.NeedModule

var generated = regexp.MustCompile(`(?m)^// Code generated .* DO NOT EDIT\.$`)

// source is the Go code of a project.
type source struct {
	root  string
	files map[string][]byte // by name from the root, with slashes
	// modules are the folders with a go.mod; views are the systems and build
	// tags to look at each with.
	modules []string
	views   [][2]string
}

// readGo reads the Go files of a project and works out with which systems and
// tags all of them are seen.
func readGo(root string) (*source, error) {
	s := &source{root: root, files: map[string][]byte{}}
	systems := map[string]bool{runtime.GOOS: true}
	tags := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			name := entry.Name()
			if path != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "vendor" || name == "testdata" || name == "node_modules") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				s.modules = append(s.modules, path)
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || !entry.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		s.files[filepath.ToSlash(rel)] = data
		for _, part := range strings.Split(strings.TrimSuffix(strings.TrimSuffix(entry.Name(), ".go"), "_test"), "_")[1:] {
			if slices.Contains([]string{"windows", "darwin", "linux"}, part) {
				systems[part] = true
			}
		}
		for line := range strings.Lines(string(data[:min(len(data), 4096)])) {
			if strings.HasPrefix(line, "package ") {
				break
			}
			if !constraint.IsGoBuild(line) {
				continue
			}
			if expr, err := constraint.Parse(strings.TrimSpace(line)); err == nil {
				wants(expr, systems, tags)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, system := range []string{"linux", "darwin", "windows"} {
		if systems[system] {
			s.views = append(s.views, [2]string{system, ""})
		}
	}
	if len(tags) > 0 {
		var all []string
		for tag := range tags {
			all = append(all, tag)
		}
		slices.Sort(all)
		s.views = append(s.views, [2]string{runtime.GOOS, strings.Join(all, ",")})
	}
	return s, nil
}

// wants collects the systems and the project's own tags a constraint names.
func wants(expr constraint.Expr, systems, tags map[string]bool) {
	switch e := expr.(type) {
	case *constraint.TagExpr:
		switch {
		case e.Tag == "windows" || e.Tag == "darwin" || e.Tag == "linux":
			systems[e.Tag] = true
		case e.Tag == "unix":
			systems["linux"] = true
		case e.Tag == "ignore" || e.Tag == "cgo" || e.Tag == "race" || strings.HasPrefix(e.Tag, "go1") || knownTag(e.Tag):
		default:
			tags[e.Tag] = true
		}
	case *constraint.NotExpr:
		// What a system lacks is seen from another one.
		if tag, ok := e.X.(*constraint.TagExpr); ok && (tag.Tag == "windows" || tag.Tag == "unix") {
			systems["linux"] = true
			systems["windows"] = systems["windows"] || tag.Tag == "unix"
		}
	case *constraint.AndExpr:
		wants(e.X, systems, tags)
		wants(e.Y, systems, tags)
	case *constraint.OrExpr:
		wants(e.X, systems, tags)
		wants(e.Y, systems, tags)
	}
}

func knownTag(tag string) bool {
	return slices.Contains([]string{"aix", "android", "dragonfly", "freebsd", "illumos", "ios", "js", "netbsd", "openbsd", "plan9", "solaris", "wasip1",
		"386", "amd64", "arm", "arm64", "loong64", "mips", "mips64", "mips64le", "mipsle", "ppc64", "ppc64le", "riscv64", "s390x", "wasm", "gc", "gccgo"}, tag)
}

// load type-checks the project in every view, with files in changed instead of
// those on disk.
func (s *source) load(ctx context.Context, env []string, changed map[string][]byte) ([]*view, error) {
	overlay := make(map[string][]byte, len(changed))
	for rel, data := range changed {
		overlay[filepath.Join(s.root, filepath.FromSlash(rel))] = data
	}
	if env == nil {
		env = os.Environ()
	}
	views := make([]*view, len(s.views)*len(s.modules))
	errs := make([]error, len(views))
	var wait sync.WaitGroup
	for i := range views {
		module, v := s.modules[i/len(s.views)], s.views[i%len(s.views)]
		wait.Go(func() {
			own := append(slices.Clone(env), "GOOS="+v[0], "CGO_ENABLED=0")
			if v[0] != runtime.GOOS {
				own = append(own, "GOARCH=amd64")
			}
			cfg := &packages.Config{Context: ctx, Mode: loadMode, Dir: module, Tests: true, Overlay: overlay, Env: own}
			if v[1] != "" {
				cfg.BuildFlags = []string{"-tags=" + v[1]}
			}
			pkgs, err := packages.Load(cfg, "./...")
			if err != nil {
				errs[i] = fmt.Errorf("glossary: load the code for %s: %w", v[0], err)
				return
			}
			views[i] = s.view(v[0], pkgs)
		})
	}
	wait.Wait()
	return views, errors.Join(errs...)
}

// rel is the name of a file of the project, or empty for one that is not.
func (s *source) rel(path string) string {
	rel, err := filepath.Rel(s.root, path)
	if err != nil {
		return ""
	}
	rel = filepath.ToSlash(rel)
	if _, ok := s.files[rel]; !ok {
		return ""
	}
	return rel
}

func (s *source) view(name string, pkgs []*packages.Package) *view {
	v := &view{name: name, packages: pkgs, order: map[token.Pos]place{}}
	for _, p := range pkgs {
		for _, file := range p.Syntax {
			rel := s.rel(p.Fset.PositionFor(file.Pos(), false).Filename)
			if rel == "" {
				continue
			}
			n := 0
			ast.Inspect(file, func(node ast.Node) bool {
				if ident, ok := node.(*ast.Ident); ok {
					v.order[ident.Pos()] = place{rel, n}
					n++
				}
				return true
			})
		}
	}
	return v
}

// uses lists every identifier of the project with what it stands for, once
// for each package a file is in.
func (s *source) uses(v *view, see func(p *packages.Package, file string, ident *ast.Ident, object types.Object)) {
	for _, p := range v.packages {
		if p.TypesInfo == nil {
			continue
		}
		for _, file := range p.Syntax {
			rel := s.rel(p.Fset.PositionFor(file.Pos(), false).Filename)
			if rel == "" {
				continue
			}
			ast.Inspect(file, func(node ast.Node) bool {
				if ident, ok := node.(*ast.Ident); ok && ident != file.Name && ident.Name != "_" {
					see(p, rel, ident, origin(p.TypesInfo.ObjectOf(ident)))
				}
				return true
			})
		}
	}
}

// origin is the declared object behind one of an instantiated generic type.
func origin(object types.Object) types.Object {
	switch o := object.(type) {
	case *types.Func:
		return o.Origin()
	case *types.Var:
		return o.Origin()
	}
	return object
}

// stands says what an identifier stands for in a way that renaming keeps:
// the place of its declaration, or the name of what another module declares.
func (v *view) stands(object types.Object) string {
	if object == nil {
		return ""
	}
	if at, ok := v.order[object.Pos()]; ok {
		return fmt.Sprintf("%s#%d", at.file, at.n)
	}
	if object.Pkg() == nil {
		return "builtin " + object.Name()
	}
	if _, ok := object.(*types.PkgName); ok {
		return "import " + object.Name()
	}
	return "outside " + object.Pkg().Path() + "." + object.Name()
}

// problems are what the compiler says, without the places, which move.
func (s *source) problems(views []*view) map[string]string {
	out := map[string]string{}
	for _, v := range views {
		for _, p := range v.packages {
			for _, e := range p.Errors {
				file, line, _ := strings.Cut(e.Pos, ":")
				where := s.rel(file)
				if where == "" {
					where = p.PkgPath
				}
				out[where+" "+e.Msg] = fmt.Sprintf("%s:%s: %s", where, line, e.Msg)
			}
		}
	}
	return out
}

// declared are the names a Go file declares, as far as its text tells.
func declared(name string, data []byte) ([]*ast.Ident, *token.FileSet, *ast.File, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, data, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, nil, err
	}
	var out []*ast.Ident
	add := func(expr ast.Expr) {
		if ident, ok := expr.(*ast.Ident); ok && ident.Name != "_" {
			out = append(out, ident)
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncDecl:
			add(n.Name)
		case *ast.TypeSpec:
			add(n.Name)
		case *ast.ValueSpec:
			for _, ident := range n.Names {
				add(ident)
			}
		case *ast.Field:
			for _, ident := range n.Names {
				add(ident)
			}
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				for _, expr := range n.Lhs {
					add(expr)
				}
			}
		case *ast.RangeStmt:
			if n.Tok == token.DEFINE {
				add(n.Key)
				add(n.Value)
			}
		}
		return true
	})
	return out, fset, file, nil
}
