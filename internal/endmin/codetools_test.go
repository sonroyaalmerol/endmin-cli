package endmin_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

const getSymbolsSource = `package pkg

type Alpha struct{}

func (Alpha) Apply() int { return 1 }

type Beta struct{}

func Run(n int) int { return helper(n) }

func helper(n int) int { return n + 1 }
`

func getSymbolsRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	repo := workerInitRepo(t)
	write(t, filepath.Join(repo, "go.mod"), "module sample\n\ngo 1.22\n")
	write(t, filepath.Join(repo, "pkg", "a.go"), getSymbolsSource)
	write(t, filepath.Join(repo, "pkg2", "b.go"), "package pkg2\n\nfunc Other() int { return 2 }\n")
	write(t, filepath.Join(repo, "notes.txt"), "not source\n")
	commitAll(t, repo)
	return repo
}

func callGetSymbols(t *testing.T, repo, args string) (string, error) {
	t.Helper()
	return endmin.GetSymbols(context.Background(), repo, workflow.CodeGraphOptions{}, json.RawMessage(args))
}

func TestGetSymbolsFile(t *testing.T) {
	repo := getSymbolsRepo(t)
	text, err := callGetSymbols(t, repo, `{"path":"pkg/a.go"}`)
	workerMust(t, err)
	for _, want := range []string{"pkg/a.go", "type Alpha", "method Alpha.Apply", "func Run", "func helper", "[5 of 5 symbols shown]"} {
		if !strings.Contains(text, want) {
			t.Fatalf("get_symbols missing %q: %q", want, text)
		}
	}
	if strings.Index(text, "type Alpha") > strings.Index(text, "method Alpha.Apply") {
		t.Fatalf("get_symbols is not ordered by line: %q", text)
	}
}

func TestGetSymbolsKinds(t *testing.T) {
	repo := getSymbolsRepo(t)
	text, err := callGetSymbols(t, repo, `{"path":"pkg/a.go","kinds":["type"]}`)
	workerMust(t, err)
	if !strings.Contains(text, "type Alpha") || !strings.Contains(text, "type Beta") || strings.Contains(text, "func Run") {
		t.Fatalf("kinds filter = %q", text)
	}
	if !strings.HasSuffix(text, "[2 of 2 symbols shown]") {
		t.Fatalf("kinds footer = %q", text)
	}
	text, err = callGetSymbols(t, repo, `{"path":"pkg/a.go","kinds":["method"]}`)
	workerMust(t, err)
	if !strings.Contains(text, "method Alpha.Apply") || strings.Contains(text, "type Alpha") {
		t.Fatalf("method filter = %q", text)
	}
}

func TestGetSymbolsQuery(t *testing.T) {
	repo := getSymbolsRepo(t)
	text, err := callGetSymbols(t, repo, `{"path":"pkg/a.go","query":"HELP"}`)
	workerMust(t, err)
	if !strings.Contains(text, "func helper") || strings.Contains(text, "func Run") {
		t.Fatalf("query filter = %q", text)
	}
	if !strings.HasSuffix(text, "[1 of 1 symbols shown]") {
		t.Fatalf("query footer = %q", text)
	}
}

func TestGetSymbolsLimit(t *testing.T) {
	repo := getSymbolsRepo(t)
	text, err := callGetSymbols(t, repo, `{"path":"pkg/a.go","limit":2}`)
	workerMust(t, err)
	if !strings.Contains(text, "type Alpha") || !strings.Contains(text, "method Alpha.Apply") || strings.Contains(text, "type Beta") {
		t.Fatalf("limit output = %q", text)
	}
	if !strings.HasSuffix(text, "[2 of 5 symbols shown]") {
		t.Fatalf("limit footer = %q", text)
	}
}

func TestGetSymbolsDirectory(t *testing.T) {
	repo := getSymbolsRepo(t)
	text, err := callGetSymbols(t, repo, `{"path":"."}`)
	workerMust(t, err)
	pkg := strings.Index(text, "pkg/a.go")
	pkg2 := strings.Index(text, "pkg2/b.go")
	if pkg < 0 || pkg2 < 0 || pkg > pkg2 {
		t.Fatalf("directory grouping = %q", text)
	}
	if !strings.HasSuffix(text, "[6 of 6 symbols shown]") {
		t.Fatalf("directory footer = %q", text)
	}
	text, err = callGetSymbols(t, repo, `{"path":"pkg","query":"apply"}`)
	workerMust(t, err)
	if !strings.Contains(text, "method Alpha.Apply") || !strings.HasSuffix(text, "[1 of 1 symbols shown]") {
		t.Fatalf("directory filter = %q", text)
	}
}

func TestGetSymbolsRejects(t *testing.T) {
	repo := getSymbolsRepo(t)
	if _, err := callGetSymbols(t, repo, `{}`); err == nil || err.Error() != endmin.ErrGetSymbolsPath {
		t.Fatalf("empty path = %v", err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"notes.txt"}`); err == nil || err.Error() != "not an indexed source file: notes.txt" {
		t.Fatalf("non-indexed file = %v", err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"../x"}`); err == nil || err.Error() != endmin.ErrGetSymbolsEscape {
		t.Fatalf("parent escape = %v", err)
	}
	outside := filepath.Join(t.TempDir(), "outside.go")
	workerMust(t, os.WriteFile(outside, []byte("package outside\n"), 0o600))
	link := filepath.Join(repo, "link.go")
	if err := os.Symlink(outside, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported: %v", err)
		}
		t.Fatal(err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"link.go"}`); err == nil || err.Error() != endmin.ErrGetSymbolsEscape {
		t.Fatalf("symlink escape = %v", err)
	}
	dirLink := filepath.Join(repo, "outdir")
	if err := os.Symlink(filepath.Dir(outside), dirLink); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported: %v", err)
		}
		t.Fatal(err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"outdir/outside.go"}`); err == nil || err.Error() != endmin.ErrGetSymbolsEscape {
		t.Fatalf("symlink dir escape = %v", err)
	}
}

func TestGetSymbolsValidatesArguments(t *testing.T) {
	repo := getSymbolsRepo(t)
	if _, err := callGetSymbols(t, repo, `{"path":"pkg/a.go","bogus":1}`); err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Fatalf("unknown field = %v", err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"pkg/a.go","kinds":["var"]}`); err == nil || !strings.Contains(err.Error(), endmin.ErrGetSymbolsKinds) || !strings.Contains(err.Error(), "var") {
		t.Fatalf("unknown kind = %v", err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"pkg/a.go","kinds":["func","type"],"limit":1}`); err != nil {
		t.Fatalf("valid kinds = %v", err)
	}
}
