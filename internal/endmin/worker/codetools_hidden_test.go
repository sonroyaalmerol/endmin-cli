package worker_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

func TestGetSymbolsHiddenPaths(t *testing.T) {
	repo := getSymbolsRepo(t)
	write(t, filepath.Join(repo, "sub", ".hidden", "x.go"), "package hidden\n\nfunc Hidden() int { return 1 }\n")
	for _, path := range []string{".git/HEAD", ".git/nonexistent", "sub/.hidden", "sub/.hidden/x.go"} {
		_, err := callGetSymbols(t, repo, fmt.Sprintf(`{"path":%q}`, path))
		if err == nil || err.Error() != worker.ErrGetSymbolsHidden {
			t.Fatalf("path %q err = %v", path, err)
		}
	}
	text, err := callGetSymbols(t, repo, `{"path":"."}`)
	must(t, err)
	if !strings.Contains(text, "pkg/a.go") {
		t.Fatalf("outline = %q", text)
	}
}
