package coding_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func TestCodeToolsDuringResearch(t *testing.T) {
	e := newEnv(t)
	must(t, os.WriteFile(filepath.Join(e.project, "go.mod"), []byte("module retrymod\n\ngo 1.22\n"), 0o600))
	source := "package retry\n\nfunc Retry(n int) int { return backoff(n) }\n\nfunc backoff(n int) int { return n }\n"
	must(t, os.WriteFile(filepath.Join(e.project, "retry.go"), []byte(source), 0o600))
	e.fake.SetAllTools(append(e.fake.All(), coding.ToolGetSymbols, coding.ToolCodeSymbols, coding.ToolCodeDefinition, coding.ToolCodeCallers, coding.ToolCodeCallees, coding.ToolCodeImpact))
	e.startResearch("Map the retry pipeline.")

	for _, name := range []string{coding.ToolGetSymbols, coding.ToolCodeSymbols, coding.ToolCodeDefinition, coding.ToolCodeCallers, coding.ToolCodeCallees, coding.ToolCodeImpact} {
		if !slices.Contains(e.activeTools(), name) {
			t.Fatalf("active tools %v lack %q", e.activeTools(), name)
		}
	}

	res, err := e.execute("get_symbols", `{"path":"retry.go"}`)
	must(t, err)
	if !strings.Contains(res.Text, "retry.go") || !strings.Contains(res.Text, "func Retry") || !strings.Contains(res.Text, "symbols shown") {
		t.Fatalf("get_symbols = %q", res.Text)
	}

	res, err = e.execute("code_symbols", `{"query":"Retry"}`)
	must(t, err)
	if !strings.Contains(res.Text, "retry.go:") || !strings.Contains(res.Text, ".Retry") {
		t.Fatalf("code_symbols = %q", res.Text)
	}

	res, err = e.execute("code_definition", `{"symbol":"retrymod.backoff"}`)
	must(t, err)
	if !strings.Contains(res.Text, "retry.go:5") {
		t.Fatalf("code_definition = %q", res.Text)
	}

	res, err = e.execute("code_callers", `{"symbol":"backoff"}`)
	must(t, err)
	if !strings.Contains(res.Text, ".Retry") {
		t.Fatalf("code_callers = %q", res.Text)
	}

	res, err = e.execute("code_callees", `{"symbol":"Retry","depth":2}`)
	must(t, err)
	if !strings.Contains(res.Text, ".backoff") {
		t.Fatalf("code_callees = %q", res.Text)
	}

	res, err = e.execute("code_impact", `{"symbols":["retrymod.backoff"]}`)
	must(t, err)
	if !strings.Contains(res.Text, "affected decls=") || !strings.Contains(res.Text, ".Retry") {
		t.Fatalf("code_impact = %q", res.Text)
	}

	res, err = e.execute("code_impact", `{"diff":true}`)
	must(t, err)
	if !strings.Contains(res.Text, "affected decls=") || !strings.Contains(res.Text, ".Retry") {
		t.Fatalf("code_impact diff = %q", res.Text)
	}

	if _, err := e.execute("code_symbols", `{}`); err == nil {
		t.Fatal("code_symbols accepted an empty query")
	}
	if _, err := e.execute("code_impact", `{}`); err == nil {
		t.Fatal("code_impact accepted no target")
	}
}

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
	return coding.GetSymbols(context.Background(), repo, codegraph.Options{}, json.RawMessage(args))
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
	if _, err := callGetSymbols(t, repo, `{}`); err == nil || err.Error() != coding.ErrGetSymbolsPath {
		t.Fatalf("empty path = %v", err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"notes.txt"}`); err == nil || err.Error() != "not an indexed source file: notes.txt" {
		t.Fatalf("non-indexed file = %v", err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"../x"}`); err == nil || err.Error() != coding.ErrGetSymbolsEscape {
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
	if _, err := callGetSymbols(t, repo, `{"path":"link.go"}`); err == nil || err.Error() != coding.ErrGetSymbolsEscape {
		t.Fatalf("symlink escape = %v", err)
	}
	dirLink := filepath.Join(repo, "outdir")
	if err := os.Symlink(filepath.Dir(outside), dirLink); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported: %v", err)
		}
		t.Fatal(err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"outdir/outside.go"}`); err == nil || err.Error() != coding.ErrGetSymbolsEscape {
		t.Fatalf("symlink dir escape = %v", err)
	}
}

func TestGetSymbolsValidatesArguments(t *testing.T) {
	repo := getSymbolsRepo(t)
	if _, err := callGetSymbols(t, repo, `{"path":"pkg/a.go","bogus":1}`); err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Fatalf("unknown field = %v", err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"pkg/a.go","kinds":["var"]}`); err == nil || !strings.Contains(err.Error(), coding.ErrGetSymbolsKinds) || !strings.Contains(err.Error(), "var") {
		t.Fatalf("unknown kind = %v", err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"pkg/a.go","kinds":["func","type"],"limit":1}`); err != nil {
		t.Fatalf("valid kinds = %v", err)
	}
}

func TestGetSymbolsHiddenPaths(t *testing.T) {
	repo := getSymbolsRepo(t)
	write(t, filepath.Join(repo, "sub", ".hidden", "x.go"), "package hidden\n\nfunc Hidden() int { return 1 }\n")
	for _, path := range []string{".git/HEAD", ".git/nonexistent", "sub/.hidden", "sub/.hidden/x.go"} {
		_, err := callGetSymbols(t, repo, fmt.Sprintf(`{"path":%q}`, path))
		if err == nil || err.Error() != coding.ErrGetSymbolsHidden {
			t.Fatalf("path %q err = %v", path, err)
		}
	}
	text, err := callGetSymbols(t, repo, `{"path":"."}`)
	workerMust(t, err)
	if !strings.Contains(text, "pkg/a.go") {
		t.Fatalf("outline = %q", text)
	}
}
