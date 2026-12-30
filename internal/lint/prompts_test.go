package lint

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

// TestEmbeddedPromptsGoThroughPrompt: every Markdown file the binary embeds
// is text for a model, so it reaches one through prompt.New or prompt.NewFS,
// which render the facts it names from code and check it names no other.
func TestEmbeddedPromptsGoThroughPrompt(t *testing.T) {
	t.Parallel()
	root := "../.."
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && (entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".")) && path != root {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		for _, problem := range embeddedPromptProblems(t, path) {
			t.Error(problem)
		}
		return nil
	})
	must.OK(t, err)
}

func embeddedPromptProblems(t *testing.T, path string) []string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	must.OK(t, err)
	var problems []string
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			doc := value.Doc
			if doc == nil {
				doc = gen.Doc
			}
			if doc == nil || !embedsMarkdown(filepath.Dir(path), doc) {
				continue
			}
			for _, name := range value.Names {
				if !wrappedByPrompt(file, name.Name) {
					problems = append(problems, fset.Position(name.Pos()).String()+": "+name.Name+" embeds Markdown for a model; hand it to prompt.New or prompt.NewFS in the declaration that uses it")
				}
			}
		}
	}
	return problems
}

// embedsMarkdown says whether a //go:embed in doc takes a Markdown
// file, directly or in a directory.
func embedsMarkdown(dir string, doc *ast.CommentGroup) bool {
	// Text would drop the //go: directives, so the comments are read raw.
	for _, comment := range doc.List {
		patterns, ok := strings.CutPrefix(comment.Text, "//go:embed ")
		if !ok {
			continue
		}
		for _, pattern := range strings.Fields(patterns) {
			matches, _ := filepath.Glob(filepath.Join(dir, pattern))
			for _, match := range matches {
				if strings.HasSuffix(match, ".md") {
					return true
				}
				found := false
				_ = filepath.WalkDir(match, func(p string, e fs.DirEntry, err error) error {
					if err == nil && !e.IsDir() && strings.HasSuffix(p, ".md") {
						found = true
						return filepath.SkipAll
					}
					return nil
				})
				if found {
					return true
				}
			}
		}
	}
	return false
}

// wrappedByPrompt says whether a top-level declaration of file both names
// the variable and calls prompt.New or prompt.NewFS.
func wrappedByPrompt(file *ast.File, name string) bool {
	for _, decl := range file.Decls {
		uses, wraps := false, false
		ast.Inspect(decl, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Ident:
				uses = uses || n.Name == name && !declares(decl, n)
			case *ast.SelectorExpr:
				if pkg, ok := n.X.(*ast.Ident); ok && pkg.Name == "prompt" && (n.Sel.Name == "New" || n.Sel.Name == "NewFS") {
					wraps = true
				}
			}
			return true
		})
		if uses && wraps {
			return true
		}
	}
	return false
}

// declares says whether ident is the name a declaration introduces, rather
// than a use of it.
func declares(decl ast.Decl, ident *ast.Ident) bool {
	gen, ok := decl.(*ast.GenDecl)
	if !ok {
		return false
	}
	for _, spec := range gen.Specs {
		if value, ok := spec.(*ast.ValueSpec); ok {
			for _, name := range value.Names {
				if name == ident {
					return true
				}
			}
		}
	}
	return false
}
