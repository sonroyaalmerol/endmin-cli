package lint

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func goSources(t *testing.T) map[string][]byte {
	t.Helper()
	root := moduleRoot(t)
	sources := map[string][]byte{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		sources[filepath.ToSlash(rel)] = src
		return nil
	})
	if err != nil {
		t.Fatalf("read the Go sources under %s: %v", root, err)
	}
	if len(sources) == 0 {
		t.Fatalf("found no Go sources under %s", root)
	}
	return sources
}

func TestGoSourcesAreFormatted(t *testing.T) {
	t.Parallel()
	for path, src := range goSources(t) {
		formatted, err := format.Source(src)
		if err != nil {
			t.Errorf("%s: expected parsable Go, got %v", path, err)
			continue
		}
		if !bytes.Equal(src, formatted) {
			t.Errorf("%s: expected gofmt output, run gofmt -w on it", path)
		}
	}
}

func TestFieldCommentsUseTheFieldName(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	for path, src := range goSources(t) {
		file, err := parser.ParseFile(fset, path, src, parser.ParseComments)
		if err != nil {
			t.Errorf("%s: expected parsable Go, got %v", path, err)
			continue
		}
		ast.Inspect(file, func(node ast.Node) bool {
			field, ok := node.(*ast.Field)
			if !ok || field.Doc == nil {
				return true
			}
			words := strings.Fields(field.Doc.Text())
			for _, name := range field.Names {
				if len(words) > 0 && namesFormerSpelling(words[0], name.Name) {
					t.Errorf("%s: expected the comment to name field %s, got %s", fset.Position(field.Doc.Pos()), name.Name, words[0])
				}
			}
			return true
		})
	}
}

func namesFormerSpelling(word, field string) bool {
	first, size := utf8.DecodeRuneInString(field)
	rest := field[size:]
	compound := strings.IndexFunc(rest, unicode.IsUpper) >= 0
	return compound && unicode.IsUpper(first) && word == string(unicode.ToLower(first))+rest
}
