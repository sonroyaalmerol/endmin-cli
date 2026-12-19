package codegraph

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
)

// MaxDeclSourceLines caps the body DeclSource returns, so one huge function
// cannot cost what reading its whole file would.
const MaxDeclSourceLines = 400

// DeclSource returns the source lines of decl, numbered as read_file numbers
// them, so a model can read one declaration instead of its whole file.
func DeclSource(root string, decl Decl) (string, error) {
	path := decl.File
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	resolved, err := fspath.ResolveExisting(path)
	if err != nil {
		return "", err
	}
	if !fspath.Within(fspath.ResolveLenient(root), resolved) {
		return "", fmt.Errorf("codegraph: %s is outside the graph root", decl.File)
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	start, end := decl.Line, max(decl.EndLine, decl.Line)
	if start < 1 || start > len(lines) {
		return "", errors.New("codegraph: the declaration's lines are not in its file; the file may have changed, read it with read_file")
	}
	end = min(end, len(lines))
	out := make([]string, 0, min(end-start+1, MaxDeclSourceLines+1))
	for line := start; line <= end; line++ {
		if line-start == MaxDeclSourceLines {
			out = append(out, fmt.Sprintf("[%d more lines omitted; read them with read_file offset %d]", end-line+1, line))
			break
		}
		out = append(out, fmt.Sprintf("%6d\t%s", line, strings.TrimSuffix(lines[line-1], "\r")))
	}
	return strings.Join(out, "\n") + "\n", nil
}
