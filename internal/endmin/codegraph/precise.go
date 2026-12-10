package codegraph

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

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
