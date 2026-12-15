package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func toolFor(t *testing.T, w workspace, name string) Tool {
	t.Helper()
	for _, tool := range builtinTools(w) {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %q is not registered", name)
	return Tool{}
}

func runTool(t *testing.T, w workspace, name, args string) (string, error) {
	t.Helper()
	return toolFor(t, w, name).Run(context.Background(), json.RawMessage(args))
}

func mustRun(t *testing.T, w workspace, name, args string) string {
	t.Helper()
	out, err := runTool(t, w, name, args)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return out
}

func TestTypedToolsAreRegisteredAndGated(t *testing.T) {
	w := workspace{root: t.TempDir()}
	names := make([]string, 0, 16)
	for _, tool := range builtinTools(w) {
		names = append(names, tool.Name)
	}
	want := []string{
		ListToolName,
		WriteToolName,
		BashToolName,
		ReadFileToolName,
		GlobFilesToolName,
		GrepSearchToolName,
		EditFileToolName,
	}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("tools = %v, want %v", names, want)
	}
	for _, name := range []string{ReadFileToolName, GlobFilesToolName, GrepSearchToolName, EditFileToolName} {
		tool := toolFor(t, w, name)
		var schema map[string]any
		if err := json.Unmarshal(tool.Parameters, &schema); err != nil {
			t.Fatalf("%s schema: %v", name, err)
		}
		if schema["additionalProperties"] != false {
			t.Errorf("%s does not forbid additional properties", name)
		}
	}
	if !gatedTool(EditFileToolName) {
		t.Fatal("edit_file must pass through the Gate")
	}
	if got := strings.Join(ReadFileArgKeys, ","); got != "path,offset,limit" {
		t.Fatalf("read_file keys = %s", got)
	}
	if got := strings.Join(EditFileArgKeys, ","); got != "path,old,new,replaceAll,expectedCount" {
		t.Fatalf("edit_file keys = %s", got)
	}
}

func TestTypedToolsRejectTraversal(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "outside.txt")
	if err := os.WriteFile(outside, []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideDir := filepath.Join(parent, "outside-dir")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape-file")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported: %v", err)
		}
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(root, "escape-dir")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported: %v", err)
		}
		t.Fatal(err)
	}
	w := workspace{root: root}
	for _, tc := range []struct {
		name string
		args string
	}{
		{ReadFileToolName, `{"path":"../outside.txt"}`},
		{ReadFileToolName, fmt.Sprintf(`{"path":%q}`, outside)},
		{ReadFileToolName, `{"path":"escape-file"}`},
		{ReadFileToolName, `{"path":"escape-dir"}`},
		{GlobFilesToolName, `{"pattern":"*","path":".."}`},
		{GlobFilesToolName, fmt.Sprintf(`{"pattern":"*","path":%q}`, outsideDir)},
		{GlobFilesToolName, `{"pattern":"*","path":"escape-dir"}`},
		{GrepSearchToolName, `{"pattern":"secret","path":".."}`},
		{GrepSearchToolName, fmt.Sprintf(`{"pattern":"secret","path":%q}`, outsideDir)},
		{GrepSearchToolName, `{"pattern":"secret","path":"escape-dir"}`},
		{EditFileToolName, `{"path":"../outside.txt","old":"secret","new":"changed"}`},
		{EditFileToolName, fmt.Sprintf(`{"path":%q,"old":"secret","new":"changed"}`, outside)},
		{EditFileToolName, `{"path":"escape-file","old":"secret","new":"changed"}`},
	} {
		if _, err := runTool(t, w, tc.name, tc.args); !errors.Is(err, ErrPathEscape) {
			t.Errorf("%s %s error = %v, want ErrPathEscape", tc.name, tc.args, err)
		}
	}
	out := mustRun(t, w, GlobFilesToolName, `{"pattern":"*"}`)
	if strings.Contains(out, "escape-file") || strings.Contains(out, "escape-dir") {
		t.Fatalf("glob followed an escaping symlink: %q", out)
	}
	data, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "secret\n" {
		t.Fatalf("outside file changed: %q", data)
	}
}

func TestReadFileReachesPastTheOldLimit(t *testing.T) {
	root := t.TempDir()
	var builder strings.Builder
	for index := 1; index <= 8000; index++ {
		fmt.Fprintf(&builder, "line %05d\n", index)
	}
	if err := os.WriteFile(filepath.Join(root, "big.txt"), []byte(builder.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	w := workspace{root: root}
	out := mustRun(t, w, ReadFileToolName, `{"path":"big.txt","offset":7000,"limit":2}`)
	if !strings.Contains(out, "line 07000") || !strings.Contains(out, "line 07001") {
		t.Fatalf("read output = %q", out)
	}
	if !strings.Contains(out, "[lines 7000-7001 of 8000") {
		t.Fatalf("footer = %q", out)
	}
}

func TestReadFileTruncationReasons(t *testing.T) {
	root := t.TempDir()
	w := workspace{root: root}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("lines.txt", "a\nb\nc\nd\n")
	out := mustRun(t, w, ReadFileToolName, `{"path":"lines.txt","limit":2}`)
	if !strings.Contains(out, "[lines 1-2 of 4 | bytes shown 2 of 8 | truncated: lines]") {
		t.Fatalf("lines footer = %q", out)
	}
	var wide strings.Builder
	for range 2000 {
		wide.WriteString(strings.Repeat("x", 100))
		wide.WriteString("\n")
	}
	write("bytes.txt", wide.String())
	out = mustRun(t, w, ReadFileToolName, `{"path":"bytes.txt"}`)
	if !strings.Contains(out, "truncated: bytes]") {
		t.Fatalf("bytes footer = %q", out)
	}
	write("width.txt", strings.Repeat("y", 3000)+"\n")
	out = mustRun(t, w, ReadFileToolName, `{"path":"width.txt"}`)
	if strings.Contains(out, strings.Repeat("y", 2500)) {
		t.Fatalf("line was not clipped: %q", out)
	}
	if !strings.Contains(out, "truncated: line-width]") {
		t.Fatalf("width footer = %q", out)
	}
	write("scan.txt", strings.Repeat("z", maxReadFileScanBytes+1))
	out = mustRun(t, w, ReadFileToolName, `{"path":"scan.txt"}`)
	if !strings.Contains(out, "of ≥1") {
		t.Fatalf("scan footer = %q", out)
	}
	if err := os.WriteFile(filepath.Join(root, "binary.dat"), []byte{'a', 0, 'b'}, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runTool(t, w, ReadFileToolName, `{"path":"binary.dat"}`); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Fatalf("binary error = %v", err)
	}
	if _, err := runTool(t, w, ReadFileToolName, `{"path":"."}`); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("directory error = %v", err)
	}
}

func TestGlobFilesFiltersAndFooters(t *testing.T) {
	root := t.TempDir()
	w := workspace{root: root}
	files := map[string]string{
		"a.go":          "package a\n",
		"b.go":          "package b\n",
		"c.go":          "package c\n",
		"d.txt":         "text\n",
		"ignored.go":    "package ignored\n",
		"keep.gen":      "generated\n",
		".git/config":   "[core]\n",
		"dir/nested.go": "package nested\n",
	}
	for name, content := range files {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("ignored.go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, w, GlobFilesToolName, `{"pattern":"*.go"}`)
	if strings.Contains(out, "ignored.go") || strings.Contains(out, ".git/config") {
		t.Fatalf("glob included excluded paths: %q", out)
	}
	if !strings.Contains(out, "dir/nested.go") || !strings.Contains(out, "a.go") {
		t.Fatalf("glob output = %q", out)
	}
	out = mustRun(t, w, GlobFilesToolName, `{"pattern":"*.go","includeIgnored":true}`)
	if !strings.Contains(out, "ignored.go") {
		t.Fatalf("includeIgnored did not include the file: %q", out)
	}
	if strings.Contains(out, ".git/config") {
		t.Fatalf(".git was not skipped: %q", out)
	}
	out = mustRun(t, w, GlobFilesToolName, `{"pattern":"*.go","limit":2}`)
	if !strings.Contains(out, "[2 of 4 matches |") {
		t.Fatalf("limit footer = %q", out)
	}
}

func TestGrepSearchFiltersContextAndFooters(t *testing.T) {
	root := t.TempDir()
	w := workspace{root: root}
	lines := []string{"alpha", "needle", "beta", "gamma", "delta", "epsilon", "zeta", "eta", "theta", "needle"}
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "skip.go"), []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("ignored.go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ignored.go"), []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, w, GrepSearchToolName, `{"pattern":"needle","include":["*.go"],"exclude":["skip*"],"context":1}`)
	if !strings.Contains(out, "a.go:2:needle") || !strings.Contains(out, "a.go:10:needle") {
		t.Fatalf("grep output = %q", out)
	}
	if !strings.Contains(out, "a.go-1-alpha") || !strings.Contains(out, "a.go-9-theta") {
		t.Fatalf("context output = %q", out)
	}
	if !strings.Contains(out, "\n--\n") {
		t.Fatalf("missing group separator: %q", out)
	}
	if strings.Contains(out, "skip.go") || strings.Contains(out, "ignored.go") {
		t.Fatalf("grep included a filtered file: %q", out)
	}
	out = mustRun(t, w, GrepSearchToolName, `{"pattern":"needle","include":["*.go"],"exclude":["skip*"],"includeIgnored":true}`)
	if !strings.Contains(out, "ignored.go:1:needle") {
		t.Fatalf("grep includeIgnored output = %q", out)
	}
	out = mustRun(t, w, GrepSearchToolName, `{"pattern":"needle","include":["*.go"],"exclude":["skip*"],"limit":1}`)
	if !strings.Contains(out, "[1 matches in 1 files | limit hit: yes |") {
		t.Fatalf("limit footer = %q", out)
	}
	if err := os.WriteFile(filepath.Join(root, "bin.dat"), []byte{'a', 0, 'b', '\n'}, 0o644); err != nil {
		t.Fatal(err)
	}
	large := bytes.Repeat([]byte("a"), maxGrepFileBytes+1)
	if err := os.WriteFile(filepath.Join(root, "large.dat"), large, 0o644); err != nil {
		t.Fatal(err)
	}
	out = mustRun(t, w, GrepSearchToolName, `{"pattern":"needle"}`)
	if !strings.Contains(out, "1 large, 1 binary") {
		t.Fatalf("skip footer = %q", out)
	}
}

func TestGrepSearchSkipsTheGitDirectory(t *testing.T) {
	root := t.TempDir()
	w := workspace{root: root}
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "config"), []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, w, GrepSearchToolName, `{"pattern":"needle","includeIgnored":true}`)
	if strings.Contains(out, ".git/config") {
		t.Fatalf(".git was not skipped: %q", out)
	}
}

func TestEditFileErrorsAndGoldenDiff(t *testing.T) {
	root := t.TempDir()
	w := workspace{root: root}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\n")
	out, err := runTool(t, w, EditFileToolName, `{"path":"a.txt","old":"five","new":"FIVE"}`)
	if err != nil {
		t.Fatal(err)
	}
	want := "--- a.txt\n+++ a.txt\n@@ -2,7 +2,7 @@\n two\n three\n four\n-five\n+FIVE\n six\n seven\n eight\nreplaced 1 occurrence(s)"
	if out != want {
		t.Fatalf("diff =\n%s\nwant\n%s", out, want)
	}
	info, err := os.Stat(filepath.Join(root, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
	write("missing.txt", "func doThing() {\n}\n")
	_, err = runTool(t, w, EditFileToolName, `{"path":"missing.txt","old":"func   doThing() {","new":"func other() {"}`)
	if err == nil || !strings.Contains(err.Error(), "closest line 1: func doThing() {") {
		t.Fatalf("missing hint error = %v", err)
	}
	write("ambiguous.txt", "x\nx\n")
	_, err = runTool(t, w, EditFileToolName, `{"path":"ambiguous.txt","old":"x","new":"y"}`)
	if err == nil || !strings.Contains(err.Error(), "at lines 1, 2") {
		t.Fatalf("ambiguous error = %v", err)
	}
	write("all.txt", "x\nx\nx\n")
	out, err = runTool(t, w, EditFileToolName, `{"path":"all.txt","old":"x","new":"y","replaceAll":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(out, "replaced 3 occurrence(s)") {
		t.Fatalf("replaceAll output = %q", out)
	}
	_, err = runTool(t, w, EditFileToolName, `{"path":"all.txt","old":"y","new":"z","expectedCount":2}`)
	if err == nil || !strings.Contains(err.Error(), "expected 2 occurrence(s)") {
		t.Fatalf("expectedCount error = %v", err)
	}
	if _, err := runTool(t, w, EditFileToolName, `{"path":"all.txt","old":"","new":"z"}`); err == nil {
		t.Fatal("empty old must fail")
	}
	if _, err := runTool(t, w, EditFileToolName, `{"path":"all.txt","old":"y","new":"y"}`); err == nil {
		t.Fatal("an identical replacement must fail")
	}
}

func TestEditFileDiffIsCapped(t *testing.T) {
	root := t.TempDir()
	w := workspace{root: root}
	var oldBuilder strings.Builder
	var newBuilder strings.Builder
	for index := range 400 {
		fmt.Fprintf(&oldBuilder, "old line %03d %s\n", index, strings.Repeat("a", 40))
		fmt.Fprintf(&newBuilder, "new line %03d %s\n", index, strings.Repeat("b", 40))
	}
	old := strings.TrimSuffix(oldBuilder.String(), "\n")
	replacement := strings.TrimSuffix(newBuilder.String(), "\n")
	if err := os.WriteFile(filepath.Join(root, "big.txt"), []byte(old+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runTool(t, w, EditFileToolName, fmt.Sprintf(`{"path":"big.txt","old":%q,"new":%q}`, old, replacement))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[diff truncated]") {
		t.Fatalf("diff was not truncated: %q", out[:min(len(out), 200)])
	}
}

func TestTypedToolsReadTheMount(t *testing.T) {
	agentDir := t.TempDir()
	prefix := filepath.Join(agentDir, "workflows", "workflow")
	db, err := base.OpenDB(filepath.Join(agentDir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fsys, err := workflow.NewVFS(db, prefix, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(prefix, "runs", "run-aaaaaa")
	other := filepath.Join(prefix, "runs", "run-bbbbbb")
	for path, body := range map[string]string{
		filepath.Join(run, "task.md"):                              "alpha\nbeta\n",
		filepath.Join(run, "01_research", "output", "research.md"): "alpha findings\n",
		filepath.Join(other, "task.md"):                            "omega secret\n",
	} {
		if err := fsys.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sub, err := fs.Sub(fsys, "runs/run-aaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	w := workspace{root: t.TempDir()}.withMount(WithMount(run, sub))
	taskPath := filepath.Join(run, "task.md")
	out := mustRun(t, w, ReadFileToolName, fmt.Sprintf(`{"path":%q}`, taskPath))
	if !strings.Contains(out, "beta") || !strings.Contains(out, "[lines 1-2 of 2") {
		t.Fatalf("mounted read_file = %q", out)
	}
	out = mustRun(t, w, GlobFilesToolName, fmt.Sprintf(`{"pattern":"*.md","path":%q}`, run))
	if !strings.Contains(out, "task.md") || !strings.Contains(out, "01_research/output/research.md") {
		t.Fatalf("mounted glob_files = %q", out)
	}
	if strings.Contains(out, "omega") {
		t.Fatalf("mounted glob_files leaked another run: %q", out)
	}
	out = mustRun(t, w, GrepSearchToolName, fmt.Sprintf(`{"pattern":"alpha","path":%q}`, run))
	if !strings.Contains(out, "task.md:1:alpha") || !strings.Contains(out, "research.md:1:alpha findings") {
		t.Fatalf("mounted grep_search = %q", out)
	}
	if strings.Contains(out, "omega") {
		t.Fatalf("mounted grep_search leaked another run: %q", out)
	}
	if _, err := runTool(t, w, EditFileToolName, fmt.Sprintf(`{"path":%q,"old":"alpha","new":"gamma"}`, taskPath)); !errors.Is(err, ErrMountReadOnly) {
		t.Fatalf("mounted edit_file error = %v", err)
	}
	data, err := fsys.ReadFile(taskPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "alpha\nbeta\n" {
		t.Fatalf("mounted file changed: %q", data)
	}
}
