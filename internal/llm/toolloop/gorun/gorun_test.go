package gorun_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/gorun"
)

func TestMain(m *testing.M) {
	sandbox.Main()
	gorun.Main()
	os.Exit(m.Run())
}

func TestScriptUsesStdinArgsAndJSON(t *testing.T) {
	dir := t.TempDir()
	code := `package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

func main() {
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		panic(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		panic(err)
	}
	fmt.Println(strings.Join(os.Args[1:], ","), payload["name"])
}
`
	result, err := gorun.Exec(t.Context(), dir, nil, gorun.Request{
		Code:  code,
		Args:  []string{"alpha", "beta"},
		Stdin: `{"name":"jo"}`,
	}, 30*time.Second, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if result.Code != 0 || strings.TrimSpace(result.Stdout) != "alpha,beta jo" {
		t.Fatalf("script result = %+v, want code 0 and stdout %q", result, "alpha,beta jo")
	}
}

const writeFileScript = `package main

import "os"

func main() {
	if err := os.WriteFile("out.txt", []byte("hello"), 0o600); err != nil {
		panic(err)
	}
}
`

func TestReadOnlyRefusesWorkspaceWritesWithoutSandbox(t *testing.T) {
	dir := t.TempDir()
	result, err := gorun.Exec(t.Context(), dir, nil, gorun.Request{Code: writeFileScript, ReadOnly: true}, 30*time.Second, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if result.Code == 0 {
		t.Fatalf("read-only script wrote a file: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(dir, "out.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("out.txt exists after read-only run: %v", err)
	}
}

func TestReadOnlyRefusesWorkspaceWritesWithSandbox(t *testing.T) {
	dir := t.TempDir()
	ctx, err := sandbox.WithMode(t.Context(), dir, "workspace-write")
	if err != nil {
		t.Fatal(err)
	}
	result, err := gorun.Exec(ctx, dir, nil, gorun.Request{Code: writeFileScript, ReadOnly: true}, 30*time.Second, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if result.Code == 0 {
		t.Fatalf("sandboxed read-only script wrote a file: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(dir, "out.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("out.txt exists after sandboxed read-only run: %v", err)
	}
}

func TestWritableScriptCreatesWorkspaceFile(t *testing.T) {
	dir := t.TempDir()
	result, err := gorun.Exec(t.Context(), dir, nil, gorun.Request{Code: writeFileScript}, 30*time.Second, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if result.Code != 0 {
		t.Fatalf("writable script failed: %+v", result)
	}
	data, err := os.ReadFile(filepath.Join(dir, "out.txt"))
	if err != nil || string(data) != "hello" {
		t.Fatalf("out.txt = %q, err %v; want hello", data, err)
	}
}

func TestCompileErrorReportsDiagnostics(t *testing.T) {
	result, err := gorun.Exec(t.Context(), t.TempDir(), nil, gorun.Request{
		Code: "package main\n\nfunc main() {\n\tundefinedName()\n}\n",
	}, 30*time.Second, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if result.Code != 1 {
		t.Fatalf("compile error exit code = %d, want 1; result %+v", result.Code, result)
	}
	if !strings.Contains(result.Stderr, "undefinedName") {
		t.Fatalf("compile error stderr = %q, want it to mention undefinedName", result.Stderr)
	}
}

func TestRuntimeErrorReportsDiagnostics(t *testing.T) {
	result, err := gorun.Exec(t.Context(), t.TempDir(), nil, gorun.Request{
		Code: "package main\n\nfunc main() {\n\tpanic(\"boom\")\n}\n",
	}, 30*time.Second, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if result.Code != 1 {
		t.Fatalf("runtime error exit code = %d, want 1; result %+v", result.Code, result)
	}
	if !strings.Contains(result.Stderr, "boom") {
		t.Fatalf("runtime error stderr = %q, want it to mention boom", result.Stderr)
	}
}

func TestTimeoutKillsScript(t *testing.T) {
	result, err := gorun.Exec(t.Context(), t.TempDir(), nil, gorun.Request{
		Code: "package main\n\nfunc main() {\n\tfor {\n\t}\n}\n",
	}, 500*time.Millisecond, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if !result.TimedOut || !errors.Is(result.ContextErr, context.DeadlineExceeded) {
		t.Fatalf("infinite loop result = %+v, want TimedOut with DeadlineExceeded", result)
	}
}

func TestLargeUnreadStdinDoesNotFailTheScript(t *testing.T) {
	result, err := gorun.Exec(t.Context(), t.TempDir(), nil, gorun.Request{
		Code:  "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"ok\")\n}\n",
		Stdin: strings.Repeat("x", 512<<10),
	}, 30*time.Second, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if result.Code != 0 || strings.TrimSpace(result.Stdout) != "ok" {
		t.Fatalf("script ignoring stdin = %+v, want code 0 and stdout ok", result)
	}
}

func TestSnippetWalksAndHashesFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	code := `err:=filepath.WalkDir(".",func(path string, entry fs.DirEntry, err error) error {
 if err!=nil || entry.IsDir() || !strings.HasSuffix(path,".go"){return err}
 b,err:=os.ReadFile(path)
 if err!=nil{return err}
 fmt.Printf("%s %x",path,sha256.Sum256(b))
 return nil
 })
 if err!=nil {panic(err)}`
	result, err := gorun.Exec(t.Context(), dir, nil, gorun.Request{Code: code, ReadOnly: true}, 30*time.Second, 64<<10)
	if err != nil || result.Code != 0 || !strings.Contains(result.Stdout, "a.go ba7816bf") {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestSnippetHasLocalNamesAndNoUnusedImports(t *testing.T) {
	code := `type X struct{Value string}
 json:=X{Value:"os.ReadFile"}
 // strings.Trim
 fmt.Println(json.Value)`
	result, err := gorun.Exec(t.Context(), t.TempDir(), nil, gorun.Request{Code: code, ReadOnly: true}, 30*time.Second, 64<<10)
	if err != nil || result.Code != 0 || strings.TrimSpace(result.Stdout) != "os.ReadFile" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestSnippetEncodesBinaryHeader(t *testing.T) {
	code := `header := make([]byte, 3600)
binary.BigEndian.PutUint32(header, 0xc340f140)
fmt.Println(base64.StdEncoding.EncodeToString(header[:4]), len(base64.StdEncoding.EncodeToString(header)))`
	result, err := gorun.Exec(t.Context(), t.TempDir(), nil, gorun.Request{Code: code, ReadOnly: true}, 30*time.Second, 64<<10)
	if err != nil || result.Code != 0 || strings.TrimSpace(result.Stdout) != "w0DxQA== 4800" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}
