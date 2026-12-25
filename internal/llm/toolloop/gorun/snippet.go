package gorun

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// Snippets can only infer a fixed set of standard library imports. A
// complete program keeps its own imports and source positions.
var snippetImports = map[string]string{
	"base64": "encoding/base64", "binary": "encoding/binary",
	"bytes": "bytes", "bufio": "bufio", "csv": "encoding/csv", "fmt": "fmt",
	"filepath": "path/filepath", "fs": "io/fs", "hex": "encoding/hex", "io": "io",
	"json": "encoding/json", "math": "math", "os": "os", "path": "path",
	"regexp": "regexp", "sha256": "crypto/sha256", "sort": "sort", "strconv": "strconv",
	"strings": "strings", "time": "time", "errors": "errors", "slices": "slices",
	"maps": "maps", "unicode": "unicode", "utf8": "unicode/utf8", "url": "net/url",
}

var ErrNetwork = errors.New("scripts have no network access")

var socketImports = []string{"net", "crypto/tls", "log/syslog", "syscall"}

var offlineNetImports = []string{"net/url", "net/netip", "net/mail"}

func opensSockets(path string) bool {
	if slices.Contains(offlineNetImports, path) {
		return false
	}
	return slices.Contains(socketImports, path) || strings.HasPrefix(path, "net/")
}

func refuseNetwork(code string) error {
	file, err := parser.ParseFile(token.NewFileSet(), "", code, 0)
	if err != nil {
		return err
	}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return err
		}
		if opensSockets(path) {
			return fmt.Errorf("%w: import %q is not allowed", ErrNetwork, path)
		}
	}
	return nil
}

// SnippetPackages lists the identifiers Yaegi can import for short statements.
func SnippetPackages() []string { return slices.Sorted(maps.Keys(snippetImports)) }

func program(code string) (string, error) {
	if _, err := parser.ParseFile(token.NewFileSet(), "", code, parser.PackageClauseOnly); err == nil {
		return code, refuseNetwork(code)
	}
	const head = "package main\n"
	body := "func main(){\n//line snippet.go:1\n" + code + "\n}\n"
	file, err := parser.ParseFile(token.NewFileSet(), "", head+body, 0)
	if err != nil {
		return "", err
	}
	var imports []string
	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || id.Obj != nil {
			return true
		}
		if pkg := snippetImports[id.Name]; pkg != "" && !slices.Contains(imports, pkg) {
			imports = append(imports, pkg)
		}
		return true
	})
	if len(imports) == 0 {
		return head + body, nil
	}
	for i, pkg := range imports {
		imports[i] = strconv.Quote(pkg)
	}
	return head + "import (\n" + strings.Join(imports, "\n") + "\n)\n" + body, nil
}
