package gorun_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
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

func runIn(t *testing.T, dir string, req gorun.Request) process.RunResult {
	t.Helper()
	temp := t.TempDir()
	env := append(os.Environ(), "TMPDIR="+temp, "TMP="+temp, "TEMP="+temp)
	result, err := gorun.Exec(t.Context(), dir, env, req, 30*time.Second, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestReadOnlyScriptWritesInTempDir(t *testing.T) {
	code := `f, err := os.CreateTemp("", "x")
if err != nil { panic(err) }
if err := os.WriteFile(f.Name(), []byte("kept"), 0o600); err != nil { panic(err) }
b, err := os.ReadFile(f.Name())
if err != nil { panic(err) }
fmt.Println(string(b))`
	result := runIn(t, t.TempDir(), gorun.Request{Code: code, ReadOnly: true})
	if result.Code != 0 || strings.TrimSpace(result.Stdout) != "kept" {
		t.Fatalf("result = %+v, want a read-only script to write and read its temp dir", result)
	}
}

const readArgScript = `b, err := os.ReadFile(os.Args[1])
if err != nil { panic(err) }
fmt.Println(string(b))`

const writeArgScript = `if err := os.WriteFile(os.Args[1], []byte("new"), 0o600); err != nil { panic(err) }`

func outsideFile(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "outside.txt")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, path
}

func assertContent(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("%s = %q, err %v; want %q", path, data, err, want)
	}
}

func TestWritableScriptCannotReadOutsideItsMounts(t *testing.T) {
	_, path := outsideFile(t)
	result := runIn(t, t.TempDir(), gorun.Request{Code: readArgScript, Args: []string{path}})
	if result.Code == 0 {
		t.Fatalf("result = %+v, want a read outside the mounts refused", result)
	}
}

func TestWritableScriptCannotWriteOutsideItsMounts(t *testing.T) {
	_, path := outsideFile(t)
	result := runIn(t, t.TempDir(), gorun.Request{Code: writeArgScript, Args: []string{path}})
	if result.Code == 0 {
		t.Fatalf("result = %+v, want a write outside the mounts refused", result)
	}
	assertContent(t, path, "old")
}

func TestWritableScriptWritesInAGrantedRoot(t *testing.T) {
	root, path := outsideFile(t)
	result := runIn(t, t.TempDir(), gorun.Request{Code: writeArgScript, Args: []string{path}, Roots: []string{root}})
	if result.Code != 0 {
		t.Fatalf("result = %+v, want a write in a granted root", result)
	}
	assertContent(t, path, "new")
}

func TestReadOnlyScriptCannotWriteInAGrantedRoot(t *testing.T) {
	root, path := outsideFile(t)
	result := runIn(t, t.TempDir(), gorun.Request{Code: writeArgScript, Args: []string{path}, Roots: []string{root}, ReadOnly: true})
	if result.Code == 0 {
		t.Fatalf("result = %+v, want a granted root of a read-only script to refuse writes", result)
	}
	assertContent(t, path, "old")
}

func TestRootsThatOverlapTheWorkspaceStillLoad(t *testing.T) {
	parent, path := outsideFile(t)
	workspace := filepath.Join(parent, "workspace")
	inner := filepath.Join(workspace, "inner")
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	result := runIn(t, workspace, gorun.Request{Code: readArgScript, Args: []string{path}, Roots: []string{inner, parent, parent}, ReadOnly: true})
	if result.Code != 0 || strings.TrimSpace(result.Stdout) != "old" {
		t.Fatalf("result = %+v, want nested and repeated roots to share one mount", result)
	}
}

func TestSnippetInfersTextAndURLImports(t *testing.T) {
	code := `u, err := url.Parse("http://host/p")
if err != nil { panic(errors.New("parse")) }
keys := slices.Sorted(maps.Keys(map[string]int{u.Host: 1}))
fmt.Println(keys[0], unicode.IsUpper('A'), utf8.RuneLen('é'))`
	result := runIn(t, t.TempDir(), gorun.Request{Code: code, ReadOnly: true})
	if result.Code != 0 || strings.TrimSpace(result.Stdout) != "host true 2" {
		t.Fatalf("result = %+v, want inferred imports to run", result)
	}
}

func TestProgramCannotOpenSockets(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	})
	code := `package main

import "net"

func main() {
	conn, err := net.Dial("tcp", "` + listener.Addr().String() + `")
	if err != nil {
		panic(err)
	}
	if err := conn.Close(); err != nil {
		panic(err)
	}
}
`
	result := runIn(t, t.TempDir(), gorun.Request{Code: code})
	if result.Code == 0 || !strings.Contains(result.Stderr, gorun.ErrNetwork.Error()) {
		t.Fatalf("result = %+v, want net.Dial refused with %q", result, gorun.ErrNetwork)
	}
}

func runWithTemp(t *testing.T, workspace, temp string, req gorun.Request) process.RunResult {
	t.Helper()
	for _, dir := range []string{workspace, temp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := append(os.Environ(), "TMPDIR="+temp, "TMP="+temp, "TEMP="+temp)
	result, err := gorun.Exec(t.Context(), workspace, env, req, 30*time.Second, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

const tempWriteScript = `f, err := os.CreateTemp("", "x")
if err != nil { panic(err) }
if err := os.WriteFile(f.Name(), []byte("kept"), 0o600); err != nil { panic(err) }
fmt.Println(filepath.Dir(os.TempDir()))`

func assertOwnTempInside(t *testing.T, temp string, result process.RunResult) {
	t.Helper()
	if result.Code != 0 || strings.TrimSpace(result.Stdout) != temp {
		t.Fatalf("result = %+v, want a temp dir of its own inside %s", result, temp)
	}
	entries, err := os.ReadDir(temp)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %v, err = %v, want only the directory made before the script left in TMPDIR", entries, err)
	}
}

func TestReadOnlyScriptOfAWorkspaceInTMPDIRWritesTempFiles(t *testing.T) {
	temp := t.TempDir()
	result := runWithTemp(t, filepath.Join(temp, "workspace"), temp, gorun.Request{Code: tempWriteScript, ReadOnly: true})
	assertOwnTempInside(t, temp, result)
}

func TestWritableScriptOfAWorkspaceInTMPDIRWritesTempFiles(t *testing.T) {
	temp := t.TempDir()
	result := runWithTemp(t, filepath.Join(temp, "workspace"), temp, gorun.Request{Code: tempWriteScript})
	assertOwnTempInside(t, temp, result)
}

func TestReadOnlyScriptWithARootInTMPDIRWritesTempFiles(t *testing.T) {
	temp := t.TempDir()
	root := filepath.Join(temp, "root")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	result := runWithTemp(t, t.TempDir(), temp, gorun.Request{Code: tempWriteScript, Roots: []string{root}, ReadOnly: true})
	assertOwnTempInside(t, temp, result)
}

func assertWorkspaceHoldsTemp(t *testing.T, result process.RunResult) {
	t.Helper()
	if result.Code == 0 || !strings.Contains(result.Stderr, gorun.ErrWorkspaceHoldsTemp.Error()) {
		t.Fatalf("result = %+v, want %q", result, gorun.ErrWorkspaceHoldsTemp)
	}
}

func TestReadOnlyWorkspaceHoldingTMPDIRIsRefused(t *testing.T) {
	workspace := t.TempDir()
	result := runWithTemp(t, workspace, filepath.Join(workspace, "tmp"), gorun.Request{Code: tempWriteScript, ReadOnly: true})
	assertWorkspaceHoldsTemp(t, result)
}

func TestReadOnlyWorkspaceThatIsTMPDIRIsRefused(t *testing.T) {
	workspace := t.TempDir()
	result := runWithTemp(t, workspace, workspace, gorun.Request{Code: tempWriteScript, ReadOnly: true})
	assertWorkspaceHoldsTemp(t, result)
}

func TestWritableWorkspaceHoldingTMPDIRKeepsItWritable(t *testing.T) {
	workspace := t.TempDir()
	result := runWithTemp(t, workspace, filepath.Join(workspace, "tmp"), gorun.Request{Code: tempWriteScript})
	if result.Code != 0 {
		t.Fatalf("result = %+v, want TMPDIR writable inside a writable workspace", result)
	}
}

func TestReadOnlyRootHoldingTMPDIRIsRefused(t *testing.T) {
	root := t.TempDir()
	result := runWithTemp(t, t.TempDir(), filepath.Join(root, "tmp"), gorun.Request{Code: tempWriteScript, Roots: []string{root}, ReadOnly: true})
	if result.Code == 0 || !strings.Contains(result.Stderr, gorun.ErrRootHoldsTemp.Error()) {
		t.Fatalf("result = %+v, want %q", result, gorun.ErrRootHoldsTemp)
	}
}

func TestWritableRootHoldingTMPDIRKeepsItWritable(t *testing.T) {
	root := t.TempDir()
	result := runWithTemp(t, t.TempDir(), filepath.Join(root, "tmp"), gorun.Request{Code: tempWriteScript, Roots: []string{root}})
	if result.Code != 0 {
		t.Fatalf("result = %+v, want TMPDIR writable inside a writable root", result)
	}
}

func assertRefusedImport(t *testing.T, code string) {
	t.Helper()
	result := runIn(t, t.TempDir(), gorun.Request{Code: code})
	if result.Code == 0 || !strings.Contains(result.Stderr, gorun.ErrNetwork.Error()) {
		t.Fatalf("result = %+v, want the import refused with %q", result, gorun.ErrNetwork)
	}
}

func TestProgramCannotImportNetHTTP(t *testing.T) {
	assertRefusedImport(t, "package main\n\nimport \"net/http\"\n\nfunc main() { println(http.MethodGet) }\n")
}

func TestProgramCannotImportSyscall(t *testing.T) {
	assertRefusedImport(t, "package main\n\nimport \"syscall\"\n\nfunc main() { println(syscall.Getpid()) }\n")
}

func TestProgramCanImportNetURL(t *testing.T) {
	result := runIn(t, t.TempDir(), gorun.Request{Code: "package main\n\nimport (\n\t\"fmt\"\n\t\"net/url\"\n)\n\nfunc main() {\n\tfmt.Println(url.QueryEscape(\"a b\"))\n}\n"})
	if result.Code != 0 || strings.TrimSpace(result.Stdout) != "a+b" {
		t.Fatalf("result = %+v, want net/url to run", result)
	}
}

func callHost(t *testing.T, ctx context.Context, code string, call gorun.Dispatcher) process.RunResult {
	t.Helper()
	result, err := gorun.Exec(ctx, t.TempDir(), nil, gorun.Request{Code: code, ReadOnly: true, Call: call}, 30*time.Second, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func echoCall(_ context.Context, name string, args json.RawMessage) (string, int, error) {
	return name + " " + string(args), 7, nil
}

func TestScriptToolAndRunReachTheDispatcher(t *testing.T) {
	code := "out, code, err := tool(\"read_file\", `{\"path\":\"a\"}`)\nfmt.Println(out, code, err)\nfmt.Println(run(\"go\", \"version\"))"
	result := callHost(t, t.Context(), code, echoCall)
	want := "read_file {\"path\":\"a\"} 7 <nil>\nrun_program {\"argv\":[\"go\",\"version\"]} 7 <nil>\n"
	if result.Stdout != want {
		t.Fatalf("result = %+v, want stdout %q", result, want)
	}
}

func TestDispatcherErrorReachesTheScriptWithItsExitCode(t *testing.T) {
	result := callHost(t, t.Context(), "out, code, err := tool(\"x\", \"{}\")\nfmt.Println(out, code, err)", func(context.Context, string, json.RawMessage) (string, int, error) {
		return "partial", 3, errors.New("refused by the user")
	})
	if result.Stdout != "partial 3 refused by the user\n" {
		t.Fatalf("result = %+v, want the output, exit code 3 and the dispatcher's error", result)
	}
}

func TestScriptWithoutADispatcherGetsAnError(t *testing.T) {
	result := callHost(t, t.Context(), "_, code, err := tool(\"x\", \"{}\")\nfmt.Println(code, err)", nil)
	if result.Stdout != "1 "+gorun.ErrNoHost.Error()+"\n" {
		t.Fatalf("result = %+v, want exit code 1 and %q", result, gorun.ErrNoHost)
	}
}

func TestOversizedHostCallIsRefusedInTheScript(t *testing.T) {
	result := callHost(t, t.Context(), "_, _, err := tool(\"x\", strings.Repeat(\"a\", 9<<20))\nfmt.Println(err)", echoCall)
	if result.Stdout != gorun.ErrCallTooLarge.Error()+"\n" {
		t.Fatalf("result = %+v, want %q", result, gorun.ErrCallTooLarge)
	}
}

func TestLargeHostResultArrivesWhole(t *testing.T) {
	large := strings.Repeat("a", 3<<20)
	result := callHost(t, t.Context(), "out, _, _ := tool(\"x\", \"{}\")\nfmt.Println(len(out), strings.Count(out, \"a\"))", func(context.Context, string, json.RawMessage) (string, int, error) {
		return large, 0, nil
	})
	if result.Stdout != "3145728 3145728\n" {
		t.Fatalf("result = %+v, want all %d bytes", result, len(large))
	}
}

func TestScriptStdinStaysSeparateFromHostCalls(t *testing.T) {
	code := "tool(\"a\", \"{}\")\nb, err := io.ReadAll(os.Stdin)\nfmt.Println(string(b), err)\nfmt.Fprint(os.Stderr, \"warned\")\ntool(\"b\", \"{}\")"
	var names []string
	result, err := gorun.Exec(t.Context(), t.TempDir(), nil, gorun.Request{Code: code, Stdin: "piped", ReadOnly: true, Call: func(_ context.Context, name string, _ json.RawMessage) (string, int, error) {
		names = append(names, name)
		return "", 0, nil
	}}, 30*time.Second, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if result.Stdout != "piped <nil>\n" || result.Stderr != "warned" || strings.Join(names, ",") != "a,b" {
		t.Fatalf("result = %+v, calls %v, want stdin, stderr and both calls", result, names)
	}
}

func TestCancelDuringAHostCallStopsTheScript(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := callHost(t, ctx, "tool(\"x\", \"{}\")\nfor {}", func(call context.Context, _ string, _ json.RawMessage) (string, int, error) {
		cancel()
		<-call.Done()
		return "", 1, call.Err()
	})
	if !errors.Is(result.ContextErr, context.Canceled) || result.TimedOut || result.Code == 0 {
		t.Fatalf("result = %+v, want a script stopped by the cancel", result)
	}
}

func TestHostCallOutputIsCapped(t *testing.T) {
	result := callHost(t, t.Context(), "fmt.Fprint(os.Stdout, strings.Repeat(\"o\", 100<<10))\nfmt.Fprint(os.Stderr, strings.Repeat(\"e\", 100<<10))", nil)
	if len(result.Stdout) != 64<<10 || len(result.Stderr) != 64<<10 || !result.Dropped || result.Code != 0 {
		t.Fatalf("stdout %d stderr %d dropped %v code %d, want both streams cut to 64 KiB and marked dropped", len(result.Stdout), len(result.Stderr), result.Dropped, result.Code)
	}
}

type firingClock struct {
	now, deadline time.Time
	expire        func()
}

func (c *firingClock) Now() time.Time { return c.now }

func (c *firingClock) AfterFunc(d time.Duration, expire func()) gorun.Timer {
	c.deadline, c.expire = c.now.Add(d), expire
	return c
}

func (c *firingClock) Stop() bool {
	running := !c.deadline.IsZero()
	c.deadline = time.Time{}
	return running
}

func (c *firingClock) Reset(d time.Duration) bool {
	c.deadline = c.now.Add(d)
	return false
}

func (c *firingClock) advance(d time.Duration) {
	c.now = c.now.Add(d)
	if !c.deadline.IsZero() && !c.now.Before(c.deadline) {
		c.expire()
	}
}

func TestProgramDeclaringItsOwnRunAndToolRuns(t *testing.T) {
	code := "package main\n\nimport \"fmt\"\n\nfunc tool() string { return \"own\" }\n\nfunc run() error {\n\tfmt.Println(tool())\n\treturn nil\n}\n\nfunc main() {\n\tif err := run(); err != nil {\n\t\tpanic(err)\n\t}\n}\n"
	result := callHost(t, t.Context(), code, echoCall)
	if result.Code != 0 || result.Stdout != "own\n" {
		t.Fatalf("result = %+v, want the program's own run and tool to win over the host's", result)
	}
}

func TestDispatcherKeepsTheArgsOfEarlierCalls(t *testing.T) {
	var kept []json.RawMessage
	result := callHost(t, t.Context(), "tool(\"x\", \"first\")\ntool(\"x\", \"other\")", func(_ context.Context, _ string, args json.RawMessage) (string, int, error) {
		kept = append(kept, args)
		return "", 0, nil
	})
	if result.Code != 0 || len(kept) != 2 || string(kept[0]) != "first" || string(kept[1]) != "other" {
		t.Fatalf("kept args = %q, result %+v, want both calls' args intact after the second call", kept, result)
	}
}

func TestSlowHostCallDoesNotTimeTheScriptOut(t *testing.T) {
	clock := &firingClock{}
	result, err := gorun.Exec(t.Context(), t.TempDir(), nil, gorun.Request{Code: "fmt.Println(tool(\"x\", \"{}\"))", ReadOnly: true, Clock: clock, Call: func(context.Context, string, json.RawMessage) (string, int, error) {
		clock.advance(time.Hour)
		return "approved", 0, nil
	}}, time.Minute, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if result.TimedOut || result.Stdout != "approved 0 <nil>\n" {
		t.Fatalf("result = %+v, want the script to finish after an hour in a host call", result)
	}
}
