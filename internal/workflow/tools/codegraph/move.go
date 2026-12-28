package codegraph

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ast/astutil"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/transaction"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph/lsp"
)

type goFile struct {
	*transaction.File
	set     *token.FileSet
	tree    *ast.File
	imports map[string]string
}

func openGo(root, filename string) (*goFile, error) {
	name := filepath.Base(filename)
	if !strings.HasSuffix(name, ".go") || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return nil, errors.New("choose ordinary Go files")
	}
	file, err := transaction.Open(filename, shownPath(root, filename))
	if err != nil {
		return nil, err
	}
	unrestricted := build.Context{GOOS: "unknown", GOARCH: "unknown", OpenFile: func(string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(file.Before)), nil }}
	if ok, err := unrestricted.MatchFile(".", name); err != nil || !ok {
		return nil, errors.New("choose files without platform constraints")
	}
	f := &goFile{File: file, set: token.NewFileSet(), imports: map[string]string{}}
	f.tree, err = parser.ParseFile(f.set, filename, file.Before, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	if ast.IsGenerated(f.tree) || strings.Contains(file.Before, "//go:") || strings.Contains(file.Before, "// +build") || strings.Contains(file.Before, "//line ") {
		return nil, errors.New("cannot move declarations in generated files or files with directives")
	}
	for _, spec := range f.tree.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, err
		}
		local := path.Base(p)
		if spec.Name != nil {
			local = spec.Name.Name
		}
		if p == "C" || local == "." || !token.IsIdentifier(local) || f.imports[local] != "" && local != "_" {
			return nil, fmt.Errorf("unsupported or ambiguous import %q", p)
		}
		f.imports[local] = p
	}
	return f, nil
}

func (f *goFile) declaration(name string, line int) (int, int, error) {
	for _, decl := range f.tree.Decls {
		var id *ast.Ident
		var doc *ast.CommentGroup
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil || d.Name.Name == "init" {
				continue
			}
			id, doc = d.Name, d.Doc
		case *ast.GenDecl:
			if d.Tok != token.TYPE || len(d.Specs) != 1 {
				continue
			}
			id, doc = d.Specs[0].(*ast.TypeSpec).Name, d.Doc
		default:
			continue
		}
		if id.Name != name || f.set.PositionFor(id.Pos(), false).Line != line {
			continue
		}
		start := decl.Pos()
		if doc != nil {
			start = doc.Pos()
		}
		lo, hi := f.set.PositionFor(start, false).Offset, f.set.PositionFor(decl.End(), false).Offset
		tail, _, _ := strings.Cut(f.Before[hi:], "\n")
		if strings.TrimSpace(tail) != "" || strings.TrimSpace(f.Before[strings.LastIndexByte(f.Before[:lo], '\n')+1:lo]) != "" {
			return 0, 0, errors.New("choose a declaration on its own lines")
		}
		return lo, hi, nil
	}
	return 0, 0, errors.New("choose the declaration line of a function, method or single type")
}

func (f *goFile) reparse(text string) error {
	var err error
	f.tree, err = parser.ParseFile(f.set, f.Path, text, parser.ParseComments|parser.SkipObjectResolution)
	return err
}

func selectors(node ast.Node) map[string]bool {
	used := map[string]bool{}
	for sel := range ast.Preorder(node) {
		if expr, ok := sel.(*ast.SelectorExpr); ok {
			if id, ok := expr.X.(*ast.Ident); ok {
				used[id.Name] = true
			}
		}
	}
	return used
}

func moveImports(src, dst *goFile) error {
	remaining, used := selectors(src.tree), selectors(dst.tree.Decls[len(dst.tree.Decls)-1])
	for _, spec := range append([]*ast.ImportSpec(nil), src.tree.Imports...) {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return err
		}
		local, alias := path.Base(importPath), ""
		if spec.Name != nil {
			local, alias = spec.Name.Name, spec.Name.Name
		}
		if local == "_" {
			continue
		}
		if !used[local] && !remaining[local] {
			return fmt.Errorf("cannot establish import name for %s", importPath)
		}
		if !used[local] {
			continue
		}
		if other := dst.imports[local]; other != "" && other != importPath {
			return fmt.Errorf("conflicting import %s", local)
		}
		if dst.imports[local] == "" {
			for _, p := range dst.imports {
				if importPath == p {
					return fmt.Errorf("conflicting alias for %s", p)
				}
			}
			if !astutil.AddNamedImport(dst.set, dst.tree, alias, importPath) {
				return fmt.Errorf("could not add %q", importPath)
			}
		}
		if !remaining[local] && !astutil.DeleteNamedImport(src.set, src.tree, alias, importPath) {
			return fmt.Errorf("could not remove %q", importPath)
		}
	}
	return nil
}

func (s Semantic) previewMove(ctx context.Context, found located, args renameArgs, key string) (string, error) {
	to, err := s.within(found.root, args.Destination)
	if err != nil {
		return "", err
	}
	from := found.at.Path
	if from == to || filepath.Dir(from) != filepath.Dir(to) || strings.HasSuffix(from, "_test.go") != strings.HasSuffix(to, "_test.go") {
		return "", errors.New("choose distinct files in one directory with matching test scope")
	}
	unchanged, err := lsp.WatchSources(found.root, from)
	if err != nil {
		return "", err
	}
	src, err := openGo(found.root, from)
	if err != nil {
		return "", err
	}
	dst, err := openGo(found.root, to)
	if err != nil {
		return "", err
	}
	if src.tree.Name.Name != dst.tree.Name.Name {
		return "", errors.New("choose files in the same Go package")
	}
	lo, hi, err := src.declaration(args.Symbol[strings.LastIndexAny(args.Symbol, ".:")+1:], found.at.Point.Line+1)
	if err != nil {
		return "", err
	}
	if err := src.reparse(src.Before[:lo] + src.Before[hi:]); err != nil {
		return "", err
	}
	if err := dst.reparse(dst.Before + "\n\n" + src.Before[lo:hi] + "\n"); err != nil {
		return "", err
	}
	if err := moveImports(src, dst); err != nil {
		return "", err
	}
	made := preview{key: key, unchanged: unchanged}
	var diff base.TextBuffer
	for _, f := range []*goFile{src, dst} {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var formatted bytes.Buffer
		if err := format.Node(&formatted, f.set, f.tree); err != nil {
			return "", err
		}
		f.After = formatted.String()
		if err := f.reparse(f.After); err != nil {
			return "", err
		}
		end := lsp.Point{Line: strings.Count(f.Before, "\n"), Character: lsp.Columns(f.Before[strings.LastIndexByte(f.Before, '\n')+1:])}
		edits := []lsp.TextEdit{{Range: lsp.Range{End: end}, NewText: f.After}}
		made.files = append(made.files, renamedFile{path: f.Path, digest: sha256.Sum256([]byte(f.Before)), edits: edits})
		diff.Add(edit.Unified(f.Shown, f.Before, f.After, edit.Lines(f.Before, f.After)), "\n")
	}
	if !unchanged() {
		return "", ErrRenameStale
	}
	if len(diff.String()) > maxDiffShown {
		return "", errors.New("move too large to review as one change")
	}
	s.previews.keep(made)
	return fmt.Sprintf(RenamePreviewFmt, diff.String(), len(made.files)), nil
}
