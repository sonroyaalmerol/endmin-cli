package toolloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/probe"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/localshell"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/contract"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

func TestEditFileDiffLineCountChanges(t *testing.T) {
	cases := []struct {
		name     string
		content  string
		old      string
		new      string
		all      bool
		updated  string
		wantBody string
		count    int
	}{
		{
			name:     "whole line deletion",
			content:  "a\nfoo\nb\n",
			old:      "foo\n",
			new:      "",
			updated:  "a\nb\n",
			wantBody: "@@ -1,3 +1,2 @@\n a\n-foo\n b",
			count:    1,
		},
		{
			name:     "two line deletion",
			content:  "keep\nx1\nx2\ntail\n",
			old:      "x1\nx2\n",
			new:      "",
			updated:  "keep\ntail\n",
			wantBody: "@@ -1,4 +1,2 @@\n keep\n-x1\n-x2\n tail",
			count:    1,
		},
		{
			name:     "whole file deletion",
			content:  "only\n",
			old:      "only\n",
			new:      "",
			updated:  "",
			wantBody: "@@ -1,1 +0,0 @@\n-only",
			count:    1,
		},
		{
			name:     "line insertion",
			content:  "a\nb\nc\n",
			old:      "b\n",
			new:      "b\nx\n",
			updated:  "a\nb\nx\nc\n",
			wantBody: "@@ -1,3 +1,4 @@\n a\n-b\n+b\n+x\n c",
			count:    1,
		},
		{
			name:     "multiline to single line",
			content:  "a\nx\ny\nb\n",
			old:      "x\ny\n",
			new:      "z\n",
			updated:  "a\nz\nb\n",
			wantBody: "@@ -1,4 +1,3 @@\n a\n-x\n-y\n+z\n b",
			count:    1,
		},
		{
			name:     "replaceall with multiline old",
			content:  "a\nx\ny\nb\nc\nd\ne\nf\ng\nh\ni\nx\ny\nz\n",
			old:      "x\ny\n",
			new:      "Q\n",
			all:      true,
			updated:  "a\nQ\nb\nc\nd\ne\nf\ng\nh\ni\nQ\nz\n",
			wantBody: "@@ -1,6 +1,5 @@\n a\n-x\n-y\n+Q\n b\n c\n d\n@@ -9,6 +8,5 @@\n g\n h\n i\n-x\n-y\n+Q\n z",
			count:    2,
		},
		{
			name:     "replaceall on one line",
			content:  "x x y\n",
			old:      "x",
			new:      "z",
			all:      true,
			updated:  "z z y\n",
			wantBody: "@@ -1,1 +1,1 @@\n-x x y\n+z z y",
			count:    2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			w := workspace{root: root}
			if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			args := fmt.Sprintf(`{"path":"a.txt","old":%q,"new":%q,"replaceAll":%v}`, tc.old, tc.new, tc.all)
			out, err := runTool(t, w, EditFileToolName, args)
			if err != nil {
				t.Fatalf("%v", err)
			}
			want := "--- a.txt\n+++ a.txt\n" + tc.wantBody + fmt.Sprintf("\nreplaced %d occurrence(s)", tc.count)
			if out != want {
				t.Fatalf("diff =\n%s\nwant\n%s", out, want)
			}
			data, err := os.ReadFile(filepath.Join(root, "a.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tc.updated {
				t.Fatalf("content = %q, want %q", data, tc.updated)
			}
		})
	}
}

// TestEditFilePreservesCRLF checks that a CRLF file can be edited with LF
// needles and that the line endings survive the write. Without the normalisation
// every edit would silently rewrite the whole file with LF, which shows up as a
// whole-file diff in a Windows contributor's commit.
func TestEditFilePreservesCRLF(t *testing.T) {
	root := t.TempDir()
	w := workspace{root: root}
	path := filepath.Join(root, "crlf.txt")
	if err := os.WriteFile(path, []byte("one\r\ntwo\r\nthree\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := `{"path":"crlf.txt","old":"two\n","new":"TWO\n"}`
	out, err := runTool(t, w, EditFileToolName, args)
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	if !strings.Contains(out, "replaced 1 occurrence(s)") {
		t.Fatalf("out = %q", out)
	}
	if strings.Contains(out, "\r") {
		t.Fatalf("diff carries CR: %q", out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "one\r\nTWO\r\nthree\r\n" {
		t.Fatalf("content = %q, want CRLF preserved", data)
	}
}

func TestRunMountIsScopedToOneRun(t *testing.T) {
	agentDir := t.TempDir()
	prefix := filepath.Join(agentDir, "workflows", "workflow")
	engine, err := storage.OpenEngine(t.Context(), agentDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := engine.Close(); err != nil {
			t.Error(err)
		}
	})
	fsys, err := workflow.NewVFS(engine, prefix, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(prefix, "runs", "run-aaaaaa")
	other := filepath.Join(prefix, "runs", "run-bbbbbb")
	for path, body := range map[string]string{
		filepath.Join(run, "task.md"):                                "alpha\n",
		filepath.Join(run, "01_research", "output", "research.md"):   "alpha findings\n",
		filepath.Join(other, "task.md"):                              "omega secret\n",
		filepath.Join(other, "01_research", "output", "research.md"): "omega findings\n",
	} {
		if err := fsys.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sub, err := fs.Sub(fsys, "runs/run-aaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	workspace := workspace{root: project}.withMount(WithMount(run, sub))
	ctx := context.Background()

	read := readFileTool(workspace)
	path := filepath.Join(run, "task.md")
	text, err := read.Run(ctx, json.RawMessage(`{"path":`+strconvQuote(path)+`}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "alpha") {
		t.Fatalf("mounted read = %q", text)
	}
	otherPath := filepath.Join(other, "task.md")
	if _, err := read.Run(ctx, json.RawMessage(`{"path":`+strconvQuote(otherPath)+`}`)); err == nil {
		t.Fatal("the run mount must not reach another run")
	}
	escape := filepath.Join(run, "task.md") + "/../../run-bbbbbb/task.md"
	if _, err := read.Run(ctx, json.RawMessage(`{"path":`+strconvQuote(escape)+`}`)); err == nil {
		t.Fatal("the run mount must not escape through ..")
	}
	relative := filepath.Join(run, "..", "run-bbbbbb", "task.md")
	if _, err := read.Run(ctx, json.RawMessage(`{"path":`+strconvQuote(relative)+`"}`)); err == nil {
		t.Fatal("the run mount must not reach a sibling run")
	}

	grep := grepSearchTool(workspace)
	text, err = grep.Run(ctx, json.RawMessage(`{"pattern":"alpha|omega","path":`+strconvQuote(run)+`}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "task.md:1:alpha") || !strings.Contains(text, "research.md:1:alpha findings") {
		t.Fatalf("mounted grep = %q", text)
	}
	if strings.Contains(text, "omega") {
		t.Fatalf("mounted grep leaked another run: %q", text)
	}

	list := listTool(workspace)
	text, err = list.Run(ctx, json.RawMessage(`{"path":`+strconvQuote(run)+`}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "task.md") || !strings.Contains(text, "01_research/") {
		t.Fatalf("mounted ls = %q", text)
	}
	if _, err := list.Run(ctx, json.RawMessage(`{"path":`+strconvQuote(other)+`}`)); err == nil {
		t.Fatal("the run mount must not list another run")
	}
}

func strconvQuote(text string) string {
	encoded, err := json.Marshal(text)
	if err != nil {
		return `""`
	}
	return string(encoded)
}

func TestReadFileBoundsANewlineFreeFile(t *testing.T) {
	root := t.TempDir()
	w := workspace{root: root}
	content := strings.Repeat("q", 3<<20)
	if err := os.WriteFile(filepath.Join(root, "long.txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, w, ReadFileToolName, `{"path":"long.txt"}`)
	if len(out) > maxReadFileOutputBytes+512 {
		t.Fatalf("output = %d bytes", len(out))
	}
	if strings.Contains(out, strings.Repeat("q", maxReadFileLineBytes+1)) {
		t.Fatal("the line was not clipped")
	}
	if !strings.Contains(out, "truncated: line-width]") {
		t.Fatalf("footer = %q", out[len(out)-160:])
	}
	if !strings.Contains(out, "of 1 ") {
		t.Fatalf("footer = %q", out[len(out)-160:])
	}
}

// readContent drives readFileContent directly so the footer and truncation
// decisions can be asserted without going through a workspace on disk.
func readContent(t *testing.T, content string, size int64, args readFileArgs) string {
	t.Helper()
	out, err := readFileContent(strings.NewReader(content), size, args)
	if err != nil {
		t.Fatalf("readFileContent: %v", err)
	}
	return out
}

// footerOf returns the last line of a readFileContent result, which is the
// lines and bytes footer.
func footerOf(out string) string {
	if index := strings.LastIndex(out, "\n"); index >= 0 {
		return out[index+1:]
	}
	return out
}

func TestReadFileContentEmptyBodyPrintsOnlyTheFooter(t *testing.T) {
	out := readContent(t, "", 0, readFileArgs{Offset: 1, Limit: 10})
	if want := "[lines 0 of 0 | bytes shown 0 of 0 | truncated: none]"; out != want {
		t.Fatalf("output = %q, want %q", out, want)
	}
	if strings.HasPrefix(out, "\n") {
		t.Fatalf("an empty body must not emit a leading newline: %q", out)
	}
}

func TestReadFileContentUnknownSizeReportsBytesRead(t *testing.T) {
	out := readContent(t, "abc\n", -1, readFileArgs{Offset: 1, Limit: 10})
	if footer := footerOf(out); !strings.Contains(footer, "bytes shown 3 of 4") {
		t.Fatalf("footer = %q, want the 3 of 4 bytes actually read", footer)
	}
}

func TestReadFileCountsBytesAcrossFragments(t *testing.T) {
	root := t.TempDir()
	w := workspace{root: root}
	if err := os.WriteFile(filepath.Join(root, "lines.txt"), []byte("a\nbb\nccc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, w, ReadFileToolName, `{"path":"lines.txt"}`)
	if !strings.Contains(out, "[lines 1-3 of 3 | bytes shown 6 of 9 | truncated: none]") {
		t.Fatalf("footer = %q", out)
	}
}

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

func TestWorkspaceAddDirsAllowReadAndWriteInsideTheirRoots(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	note := filepath.Join(extra, "note.txt")
	if err := os.WriteFile(note, []byte("before\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := newWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	WithAddDirs([]string{extra})(&w)
	if out := mustRun(t, w, ReadFileToolName, fmt.Sprintf(`{"path":%q}`, note)); !strings.Contains(out, "before") {
		t.Fatalf("read = %q, want the add-dir file", out)
	}
	mustRun(t, w, EditFileToolName, fmt.Sprintf(`{"path":%q,"old":"before","new":"after"}`, note))
	if data, err := os.ReadFile(note); err != nil || string(data) != "after\n" {
		t.Fatalf("edited add-dir file = %q, err %v", data, err)
	}
	added := filepath.Join(extra, "added.txt")
	mustRun(t, w, WriteToolName, fmt.Sprintf(`{"path":%q,"content":"new\n"}`, added))
	if data, err := os.ReadFile(added); err != nil || string(data) != "new\n" {
		t.Fatalf("written add-dir file = %q, err %v", data, err)
	}
}

func TestWorkspaceAddDirsRefusePathsOutsideEveryRoot(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := newWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	WithAddDirs([]string{extra})(&w)
	for _, tool := range []struct {
		name string
		args string
	}{
		{ReadFileToolName, fmt.Sprintf(`{"path":%q}`, outside)},
		{EditFileToolName, fmt.Sprintf(`{"path":%q,"old":"secret","new":"changed"}`, outside)},
		{WriteToolName, fmt.Sprintf(`{"path":%q,"content":"gone"}`, outside)},
	} {
		if _, err := runTool(t, w, tool.name, tool.args); !errors.Is(err, ErrPathEscape) {
			t.Errorf("%s %s error = %v, want ErrPathEscape", tool.name, tool.args, err)
		}
	}
}

type questionCounter struct {
	asked int
}

func (q *questionCounter) Select(ctx context.Context, title string, options []string) (string, bool) {
	q.asked++
	return options[0], true
}

func TestWorkspaceRefusesHomeSecretsAndAgentFilesWithoutAsking(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	agentDir := filepath.Join(home, "endmin-agent")
	for _, path := range []string{filepath.Join(home, ".ssh", "id_rsa"), filepath.Join(agentDir, "workflows", "plan.toml")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	asker := &questionCounter{}
	w, err := newWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	WithOutside(guard.AskOutside(asker, agentDir))(&w)
	for _, path := range []string{"~/.ssh/id_rsa", "~/endmin-agent/workflows/plan.toml"} {
		if _, err := runTool(t, w, ReadFileToolName, fmt.Sprintf(`{"path":%q}`, path)); !errors.Is(err, ErrPathEscape) {
			t.Fatalf("read of %s error = %v, want ErrPathEscape", path, err)
		}
	}
	if asker.asked != 0 {
		t.Fatalf("the user was asked %d times about ~/ paths that must be refused, want 0", asker.asked)
	}
}

func TestWorkspaceAddDirsKeepTheAgentDirClosed(t *testing.T) {
	root := t.TempDir()
	agentDir := t.TempDir()
	path := filepath.Join(agentDir, "private.txt")
	if err := os.WriteFile(path, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := newWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	WithAddDirs([]string{agentDir})(&w)
	w.agentDir = fspath.ResolveLenient(agentDir)
	if _, err := runTool(t, w, ReadFileToolName, fmt.Sprintf(`{"path":%q}`, path)); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("read error = %v, want ErrPathEscape", err)
	}
}

func TestWorkspaceAddDirsHideTheAgentDirInWalks(t *testing.T) {
	parent := t.TempDir()
	agentDir := filepath.Join(parent, "agent")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "private.txt"), []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "public.txt"), []byte("visible\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	w, err := newWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	WithAddDirs([]string{parent})(&w)
	w.agentDir = fspath.ResolveLenient(agentDir)
	globOut := mustRun(t, w, GlobFilesToolName, fmt.Sprintf(`{"pattern":"*","path":%q,"includeIgnored":true}`, parent))
	if strings.Contains(globOut, "private.txt") || !strings.Contains(globOut, "public.txt") {
		t.Fatalf("glob = %q, want public.txt without private.txt", globOut)
	}
	grepOut := mustRun(t, w, GrepSearchToolName, fmt.Sprintf(`{"pattern":"secret|visible","path":%q,"includeIgnored":true}`, parent))
	if strings.Contains(grepOut, "private.txt") || strings.Contains(grepOut, "secret") || !strings.Contains(grepOut, "public.txt") {
		t.Fatalf("grep = %q, want public.txt without private.txt", grepOut)
	}
}

func TestWalksOutsideTheWorkspaceSkipSecretsInsideAnApprovedFolder(t *testing.T) {
	folder := t.TempDir()
	if err := os.MkdirAll(filepath.Join(folder, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, ".ssh", "id_rsa"), []byte("needle key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "notes.txt"), []byte("needle notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := newWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	WithOutside(guard.AskOutside(&questionCounter{}, ""))(&w)
	for _, includeIgnored := range []string{"false", "true"} {
		globOut := mustRun(t, w, GlobFilesToolName, fmt.Sprintf(`{"pattern":"*","path":%q,"includeIgnored":%s}`, folder, includeIgnored))
		if strings.Contains(globOut, "id_rsa") || !strings.Contains(globOut, "notes.txt") {
			t.Fatalf("glob with includeIgnored=%s = %q, want notes.txt without id_rsa", includeIgnored, globOut)
		}
		grepOut := mustRun(t, w, GrepSearchToolName, fmt.Sprintf(`{"pattern":"needle","path":%q,"includeIgnored":%s}`, folder, includeIgnored))
		if strings.Contains(grepOut, "id_rsa") || strings.Contains(grepOut, "key") || !strings.Contains(grepOut, "notes.txt:1:needle notes") {
			t.Fatalf("grep with includeIgnored=%s = %q, want notes.txt without id_rsa", includeIgnored, grepOut)
		}
	}
}

func TestWalksOfAnApprovedFolderUnderADotDirectoryListItsFiles(t *testing.T) {
	folder := filepath.Join(t.TempDir(), ".config", "nvim")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "init.lua"), []byte("needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := newWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	WithAddDirs([]string{folder})(&w)
	questions := &questionCounter{}
	WithOutside(guard.AskOutside(questions, ""))(&w)
	globOut := mustRun(t, w, GlobFilesToolName, fmt.Sprintf(`{"pattern":"*","path":%q}`, folder))
	if !strings.Contains(globOut, "init.lua") {
		t.Fatalf("glob of %s = %q, want init.lua listed", folder, globOut)
	}
	grepOut := mustRun(t, w, GrepSearchToolName, fmt.Sprintf(`{"pattern":"needle","path":%q}`, folder))
	if !strings.Contains(grepOut, "init.lua:1:needle") {
		t.Fatalf("grep of %s = %q, want init.lua:1 matched", folder, grepOut)
	}
	if questions.asked != 0 {
		t.Fatalf("questions = %d, want 0: an attached folder is in the workspace and needs no question", questions.asked)
	}
}

func TestWalksOfAnAllowedOutsideFolderUnderADotDirectoryListItsFiles(t *testing.T) {
	folder := filepath.Join(t.TempDir(), ".config", "nvim")
	if err := os.MkdirAll(filepath.Join(folder, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "init.lua"), []byte("needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "secrets", "token.txt"), []byte("needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := newWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	WithOutside(func(context.Context, string, guard.Access) error { return nil })(&w)
	globOut := mustRun(t, w, GlobFilesToolName, fmt.Sprintf(`{"pattern":"*","path":%q}`, folder))
	if !strings.Contains(globOut, "init.lua") {
		t.Fatalf("glob of %s = %q, want init.lua listed", folder, globOut)
	}
	grepOut := mustRun(t, w, GrepSearchToolName, fmt.Sprintf(`{"pattern":"needle","path":%q}`, folder))
	if !strings.Contains(grepOut, "init.lua:1:needle") {
		t.Fatalf("grep of %s = %q, want init.lua:1 matched", folder, grepOut)
	}
	if strings.Contains(grepOut, "token.txt") {
		t.Fatalf("grep of %s = %q, want the secrets subtree skipped", folder, grepOut)
	}
}

func TestWorkspaceAddDirsUseTheirOwnIgnoreRules(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "workspace")
	extra := filepath.Join(parent, "extra")
	build := filepath.Join(parent, "build")
	for _, dir := range []string{root, extra, build} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".*\nbuild/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extra, "a.go"), []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "b.go"), []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w, err := newWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	WithAddDirs([]string{extra, build})(&w)
	globExtra := mustRun(t, w, GlobFilesToolName, fmt.Sprintf(`{"pattern":"*.go","path":%q}`, extra))
	if !strings.Contains(globExtra, "a.go") {
		t.Fatalf("glob extra = %q, want a.go", globExtra)
	}
	grepExtra := mustRun(t, w, GrepSearchToolName, fmt.Sprintf(`{"pattern":"needle","path":%q}`, extra))
	if !strings.Contains(grepExtra, "a.go:1:needle") {
		t.Fatalf("grep extra = %q, want a.go:1:needle", grepExtra)
	}
	globBuild := mustRun(t, w, GlobFilesToolName, fmt.Sprintf(`{"pattern":"*.go","path":%q}`, build))
	if !strings.Contains(globBuild, "b.go") {
		t.Fatalf("glob build = %q, want b.go", globBuild)
	}
	grepBuild := mustRun(t, w, GrepSearchToolName, fmt.Sprintf(`{"pattern":"needle","path":%q}`, build))
	if !strings.Contains(grepBuild, "b.go:1:needle") {
		t.Fatalf("grep build = %q, want b.go:1:needle", grepBuild)
	}
}

func TestWorkspaceAddDirsRespectTheirOwnIgnoreRules(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	if err := os.MkdirAll(filepath.Join(extra, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extra, ".git", "info", "exclude"), []byte("excluded.go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extra, "excluded.go"), []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extra, "included.go"), []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w, err := newWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	WithAddDirs([]string{extra})(&w)
	globOut := mustRun(t, w, GlobFilesToolName, fmt.Sprintf(`{"pattern":"*.go","path":%q}`, extra))
	if strings.Contains(globOut, "excluded.go") || !strings.Contains(globOut, "included.go") {
		t.Fatalf("glob = %q, want included.go without excluded.go", globOut)
	}
	grepOut := mustRun(t, w, GrepSearchToolName, fmt.Sprintf(`{"pattern":"needle","path":%q}`, extra))
	if strings.Contains(grepOut, "excluded.go") || !strings.Contains(grepOut, "included.go:1:needle") {
		t.Fatalf("grep = %q, want included.go:1:needle without excluded.go", grepOut)
	}
}

func TestWorkspaceAddDirsAllowedRootsNameEveryRoot(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := newWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	WithAddDirs([]string{extra})(&w)
	if _, err := runTool(t, w, ReadFileToolName, fmt.Sprintf(`{"path":%q}`, outside)); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("read error = %v, want ErrPathEscape", err)
	}
	roots := w.allowedRoots()
	if !strings.Contains(roots, "allowed roots are") {
		t.Fatalf("roots = %q, want the plural allowed roots wording", roots)
	}
	for _, want := range []string{w.root, fspath.ResolveLenient(extra)} {
		if !strings.Contains(roots, want) {
			t.Fatalf("roots = %q, want it to name %s", roots, want)
		}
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
	if !strings.Contains(out, "[lines 1-2 of 4 | bytes shown 2 of 8 | truncated: lines | read on with offset 3]") {
		t.Fatalf("lines footer = %q", out)
	}
	var wide strings.Builder
	for range 2000 {
		wide.WriteString(strings.Repeat("x", 100))
		wide.WriteString("\n")
	}
	write("bytes.txt", wide.String())
	out = mustRun(t, w, ReadFileToolName, `{"path":"bytes.txt"}`)
	if !strings.Contains(out, "truncated: bytes | read on with offset ") {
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

func TestGrepCollectorFileEmptyInputHasNoMatches(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile(".*"), limit: 100}
	c.file("f.txt", bytes.NewReader(nil))
	if len(c.out) != 0 || c.files != 0 || c.matches != 0 {
		t.Fatalf("empty input produced out=%q files=%d matches=%d, want no output and zero counts", c.out, c.files, c.matches)
	}
}

func TestGrepCollectorFileDropsTrailingEmptyLine(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("^$"), limit: 100}
	c.file("f.txt", bytes.NewReader([]byte("a\n")))
	if len(c.out) != 0 || c.matches != 0 {
		t.Fatalf("trailing newline produced out=%q matches=%d, want the empty line after the final newline dropped", c.out, c.matches)
	}
}

func TestGrepCollectorFileLoneNewlineIsOneEmptyLine(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("^$"), limit: 100}
	c.file("f.txt", bytes.NewReader([]byte("\n")))
	want := "f.txt:1:\n"
	if string(c.out) != want {
		t.Fatalf("out=%q, want %q for a single empty line", c.out, want)
	}
}

func TestGrepCollectorFileMatchesCRLFLinesWithoutCarriageReturn(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("needle$"), limit: 100}
	c.file("f.txt", bytes.NewReader([]byte("first\r\nneedle\r\nlast\r\n")))
	want := "f.txt:2:needle\n"
	if string(c.out) != want {
		t.Fatalf("out=%q, want %q with the trailing carriage return trimmed from match and output", c.out, want)
	}
}

func TestGrepCollectorFileMatchesLineBytesBeyondOutputClip(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("needle"), limit: 100}
	data := strings.Repeat("a", maxGrepSearchLine+50) + "needle\n"
	c.file("f.txt", bytes.NewReader([]byte(data)))
	want := "f.txt:1:" + strings.Repeat("a", maxGrepSearchLine) + "\n"
	if c.matches != 1 || string(c.out) != want {
		t.Fatalf("matches=%d out=%q, want %q with the match past byte %d of the line found", c.matches, c.out, want, maxGrepSearchLine)
	}
}

func TestGrepCollectorFileClipsLongMatchedLineOutput(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("needle"), limit: 100}
	data := strings.Repeat("a", maxGrepSearchLine+50) + "needle\n"
	c.file("f.txt", bytes.NewReader([]byte(data)))
	want := "f.txt:1:" + strings.Repeat("a", maxGrepSearchLine) + "\n"
	if string(c.out) != want {
		t.Fatalf("out=%q, want %q with the matched line clipped to %d bytes", c.out, want, maxGrepSearchLine)
	}
}

func TestGrepCollectorFileMergesContextSpans(t *testing.T) {
	lines := []string{"zero", "needle one", "two", "three", "needle two", "five", "six", "seven", "needle three"}
	c := &grepCollector{pattern: regexp.MustCompile("needle"), context: 1, limit: 100}
	c.file("f.txt", bytes.NewReader([]byte(strings.Join(lines, "\n")+"\n")))
	want := strings.Join([]string{
		"f.txt-1-zero",
		"f.txt:2:needle one",
		"f.txt-3-two",
		"f.txt-4-three",
		"f.txt:5:needle two",
		"f.txt-6-five",
		"--",
		"f.txt-8-seven",
		"f.txt:9:needle three",
	}, "\n") + "\n"
	if string(c.out) != want {
		t.Fatalf("out=%q, want %q with adjacent context merged and a separator between spans", c.out, want)
	}
}

func TestGrepCollectorFileEmitsPostContextAfterLimitHit(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("needle"), context: 1, limit: 1}
	c.file("f.txt", bytes.NewReader([]byte("needle\nafter\ntail\n")))
	want := "f.txt:1:needle\nf.txt-2-after\n"
	if string(c.out) != want || c.matches != 1 || c.files != 1 {
		t.Fatalf("out=%q matches=%d files=%d, want %q and one match in one file", c.out, c.matches, c.files, want)
	}
}

func TestGrepCollectorFileSeparatesSpansAcrossFiles(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("needle"), limit: 100}
	c.file("a.txt", bytes.NewReader([]byte("needle\n")))
	c.file("b.txt", bytes.NewReader([]byte("needle\n")))
	want := "a.txt:1:needle\n--\nb.txt:1:needle\n"
	if string(c.out) != want {
		t.Fatalf("out=%q, want %q with a separator between the spans of two files", c.out, want)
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

type lateCancelContext struct {
	context.Context
	calls int
}

func (c *lateCancelContext) Err() error {
	c.calls++
	if c.calls == 1 {
		return nil
	}
	return context.Canceled
}

func TestSearchToolsReturnWalkErrors(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := workspace{root: root}
	tests := []struct {
		name string
		args string
	}{
		{name: GlobFilesToolName, args: `{"pattern":"*.txt"}`},
		{name: GrepSearchToolName, args: `{"pattern":"alpha"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &lateCancelContext{Context: context.Background()}
			if _, err := toolFor(t, w, tt.name).Run(ctx, json.RawMessage(tt.args)); !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want context.Canceled", err)
			}
		})
	}
}

func TestGitInspectRejectsOptionInjection(t *testing.T) {
	g := git.Open(t.TempDir())
	if _, err := gitInspect(t.Context(), g, gitInspectArgs{Action: "diff", Ref: "--output=/tmp/x"}, nil); !errors.Is(err, errGitInspectRef) {
		t.Fatalf("a ref that is an option = %v, want %v", err, errGitInspectRef)
	}
	if _, err := gitInspect(t.Context(), g, gitInspectArgs{Action: "push"}, nil); !errors.Is(err, errGitInspectAction) {
		t.Fatalf("an unknown action = %v, want %v", err, errGitInspectAction)
	}
	if _, err := (projectcheck.Request{Runner: "go", Kind: "test", Packages: []string{"-exec=sh"}}).Argv(t.TempDir()); err == nil {
		t.Fatal("a package that is a flag was accepted")
	}
}

func TestGitInspectToolReadsARepository(t *testing.T) {
	testkit.RequireGit(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, dir, "add", "-A")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first commit")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := gitInspectTool(workspace{root: dir})
	for action, want := range map[string]string{"status": " M a.txt", "diff": "+two", "log": "first commit", "show": "a.txt"} {
		out, err := tool.Run(t.Context(), json.RawMessage(`{"action":"`+action+`"}`))
		if err != nil || !strings.Contains(out, want) {
			t.Fatalf("%s = %q, %v; want %q", action, out, err, want)
		}
	}
}

func TestGoCheckReportKeepsOnlyFailures(t *testing.T) {
	if got := checkReport("go test ./...", process.RunResult{Stdout: "ok  \tpkg/a\t0.1s\n"}); got != "go test ./...: pass" {
		t.Fatalf("pass report = %q", got)
	}
	got := checkReport("go test ./...", process.RunResult{Code: 1, Stdout: "ok  \tpkg/a\t0.1s\n?   \tpkg/b\t[no test files]\n--- FAIL: TestX (0.00s)\n    x_test.go:9: boom\nFAIL\tpkg/c\t0.2s\n"})
	if strings.Contains(got, "pkg/a") || strings.Contains(got, "pkg/b") || !strings.Contains(got, "x_test.go:9: boom") || !strings.Contains(got, "FAIL\tpkg/c") {
		t.Fatalf("fail report = %q", got)
	}
}

func TestShellGuardRedirectsOnlyExpressibleDevCommands(t *testing.T) {
	for command, want := range map[string]string{
		"git status":                        "git_inspect",
		"git diff --stat -- a.go":           "git_inspect",
		"go test -run TestX ./pkg":          "project_check",
		"go vet ./...":                      "project_check",
		"go test -race ./...":               "project_check",
		"gofmt -l .":                        "project_check",
		"golangci-lint run ./internal/...":  "project_check",
		"golangci-lint run --fix":           "",
		"gofmt -w a.go":                     "",
		"git diff --name-only":              "",
		"git diff | head":                   "",
		"go build ./... && go vet":          "",
		"cargo bench":                       "",
		"npm run bench":                     "",
		"python -m pytest --benchmark-only": "",
		"go test -bench=. -benchmem ./pkg":  "",
		"git commit -m x":                   "",
	} {
		notices, _ := guard.Check(guard.Warn, command)
		got := ""
		if len(notices) > 0 {
			got = notices[0]
		}
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Fatalf("%q notices = %v, want %q", command, notices, want)
		}
	}
}

func TestGoCheckRaceAddsTheFlagToBuildAndTest(t *testing.T) {
	for _, kind := range []string{"build", "test"} {
		argv, err := (projectcheck.Request{Runner: "go", Kind: kind, Race: true}).Argv(t.TempDir())
		if err != nil || !slices.Contains(argv, "-race") {
			t.Fatalf("project_check %s with race = %v, %v; want -race in the command", kind, argv, err)
		}
		argv, err = (projectcheck.Request{Runner: "go", Kind: kind}).Argv(t.TempDir())
		if err != nil || slices.Contains(argv, "-race") {
			t.Fatalf("project_check %s without race = %v, %v; want no -race", kind, argv, err)
		}
	}
	if _, err := (projectcheck.Request{Runner: "go", Kind: "vet", Race: true}).Argv(t.TempDir()); err == nil {
		t.Fatal("project_check vet with race was accepted; go vet has no race detector")
	}
}

func TestGoCheckReportFlagsARunPatternThatMatchedNothing(t *testing.T) {
	none := checkReport("go test -count=1 -run TestTypo ./...", process.RunResult{Stdout: "ok  \tpkg/a\t0.1s [no tests to run]\n?   \tpkg/b\t[no test files]\n"})
	if !strings.Contains(none, "no test matched") {
		t.Fatalf("report when no test ran = %q, want it to say no test matched", none)
	}
	some := checkReport("go test -count=1 -run TestX ./...", process.RunResult{Stdout: "ok  \tpkg/a\t0.1s [no tests to run]\nok  \tpkg/c\t0.2s\n"})
	if some != "go test -count=1 -run TestX ./...: pass" {
		t.Fatalf("report when one package ran a test = %q, want a plain pass", some)
	}
}

func TestGoCheckTakesActionLikeGitInspect(t *testing.T) {
	var args projectcheck.Request
	if err := DecodeArgs(json.RawMessage(`{"action":"vet"}`), &args); err != nil {
		t.Fatalf("project_check with action = %v; want it accepted as kind, the name git_inspect uses", err)
	}
	argv, err := args.Argv(t.TempDir())
	if err != nil || strings.Join(argv, " ") != "go vet ./..." {
		t.Fatalf("project_check action vet = %v, %v; want go vet ./...", argv, err)
	}
}

func TestGoCheckFmtListsUnformattedFilesWithTheirDiff(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\nfunc  A( ) {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.go"), []byte("package a\n\nfunc B() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := projectCheckTool(workspace{root: dir})
	out, err := tool.Run(t.Context(), json.RawMessage(`{"kind":"fmt"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "fail") || !strings.Contains(out, "a.go") || !strings.Contains(out, "+func A() {}") {
		t.Fatalf("project_check fmt with an unformatted a.go = %q, want a failure naming a.go with its diff", out)
	}
	if strings.Contains(out, "b.go") {
		t.Fatalf("project_check fmt = %q, want only the unformatted file named", out)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nfunc A() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = tool.Run(t.Context(), json.RawMessage(`{"kind":"fmt"}`))
	if err != nil || !strings.HasSuffix(out, ": pass") {
		t.Fatalf("project_check fmt on formatted files = %q, %v; want a pass", out, err)
	}
}

func TestGoCheckFmtTurnsPackagePatternsIntoDirectories(t *testing.T) {
	argv, err := (projectcheck.Request{Runner: "go", Kind: "fmt", Packages: []string{"./...", "./internal/x/..."}}).Argv(t.TempDir())
	if err != nil || strings.Join(argv, " ") != "gofmt -l -d . ./internal/x" {
		t.Fatalf("project_check fmt argv = %v, %v; want gofmt -l -d . ./internal/x", argv, err)
	}
	if _, err := (projectcheck.Request{Runner: "go", Kind: "fmt", Race: true}).Argv(t.TempDir()); err == nil {
		t.Fatal("project_check fmt with race was accepted")
	}
}

// Other agents ask for lines as start_line and end_line, or startLine and endLine.
func TestReadFileTakesALineRange(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("one\ntwo\nthree\nfour\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := workspace{root: root}
	for _, args := range []string{`{"path":"a.txt","start_line":2,"end_line":3}`, `{"path":"a.txt","startLine":2,"endLine":3}`} {
		out := mustRun(t, w, ReadFileToolName, args)
		if !strings.Contains(out, "two") || !strings.Contains(out, "three") || strings.Contains(out, "one") || strings.Contains(out, "four") {
			t.Fatalf("read %s:\n%s", args, out)
		}
	}
}

func TestGoCheckFailsAfterItsEmbeddedFileIsRenamed(t *testing.T) {
	root := t.TempDir()
	page := filepath.Join(root, "page.html")
	write := func(path, text string) {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "go.mod"), "module example.com/m\n\ngo 1.22\n")
	write(filepath.Join(root, "a.go"), "package m\n\nimport _ \"embed\"\n\n//go:embed page.html\nvar Page string\n")
	write(page, "<p>hello</p>\n")
	ws, err := newWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	tool := projectCheckTool(ws)
	build := func() string {
		out, err := tool.Run(t.Context(), json.RawMessage(`{"kind":"build"}`))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := build(); !strings.HasSuffix(out, ": pass") {
		t.Fatalf("build with the embedded file present = %q, want a pass", out)
	}
	if err := os.Rename(page, filepath.Join(root, "renamed.html")); err != nil {
		t.Fatal(err)
	}
	if out := build(); !strings.Contains(out, ": fail") || !strings.Contains(out, filepath.Base(page)) {
		t.Fatalf("build after the embedded file was renamed = %q, want a failure naming the missing file", out)
	}
}

func TestReadFileWidthExcludesLineEnding(t *testing.T) {
	for _, ending := range []string{"", "\n", "\r\n"} {
		body := strings.Repeat("x", maxReadFileLineBytes) + ending
		out := readContent(t, body, int64(len(body)), readFileArgs{Offset: 1, Limit: 1})
		if !strings.HasSuffix(out, "truncated: none]") {
			t.Fatalf("exact width with %q: %s", ending, footerOf(out))
		}
	}
}

func TestSkillOfIncludesReferenceReads(t *testing.T) {
	for _, args := range []string{`{"name":"go"}`, `{"name":" go ","path":"ref/errors.md"}`} {
		if got := SkillOf(ReadSkillName, []byte(args)); got != "go" {
			t.Fatalf("SkillOf(%s) = %q", args, got)
		}
		if got := SkillOf("other", []byte(args)); got != "" {
			t.Fatalf("unrelated call credited to %q", got)
		}
	}
}

func TestGrepCollectorAcrossReaderBoundary(t *testing.T) {
	c := &grepCollector{pattern: regexp.MustCompile("needle[0-9]"), limit: 100}
	data := strings.Repeat("a\n", 32767) + "needle1\r\n" + strings.Repeat("b", 70000) + "needle2\nneedle3"
	c.file("f", strings.NewReader(data))
	want := "f:32768:needle1\nf:32769:" + strings.Repeat("b", maxGrepSearchLine) + "\nf:32770:needle3\n"
	if string(c.out) != want {
		t.Fatalf("output = %q, want %q", c.out, want)
	}
}

func TestReadFileCountsSkippedLinesAcrossBuffers(t *testing.T) {
	data := strings.Repeat("abc\r\n", 30000) + "end"
	out := readContent(t, data, -1, readFileArgs{Offset: 1, Limit: 1})
	want := "[lines 1-1 of 30001 | bytes shown 3 of 150003 | truncated: lines | read on with offset 2]"
	if footerOf(out) != want {
		t.Fatalf("footer = %q, want %q", footerOf(out), want)
	}
}

func TestMeasurePreservesCommandOutputAndStatus(t *testing.T) {
	tool := runProgramTool(workspace{root: t.TempDir(), guard: guard.Strict})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const helperMode = "__endmin_run_program_helper"
	measured := func(verb string, args ...string) json.RawMessage {
		raw, err := json.Marshal(runProgramArgs{programArgs: programArgs{Argv: append([]string{exe, helperMode, verb}, args...)}, Measure: true})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	out, err := tool.Run(t.Context(), measured("args", "sample"))
	if err != nil || !strings.HasPrefix(out, "wall time (including startup): ") || !strings.Contains(out, "sample") || !strings.Contains(out, "exit code: 0") {
		t.Fatalf("measured command lost timing, output or status: %q, %v", out, err)
	}
	out, err = tool.Run(t.Context(), measured("fail"))
	if err != nil || !strings.Contains(out, "exit code: 1") {
		t.Fatalf("measured failure = %q, %v", out, err)
	}
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"argv":["cat","file"],"measure":true}`)); err == nil || !strings.Contains(err.Error(), "shell-guard") {
		t.Fatalf("timing bypassed the shell guard: %v", err)
	}
}

func TestListMeasuresOnlyWorkspaceFiles(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "project")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{parent, root} {
		if err := os.WriteFile(filepath.Join(dir, "artifact"), []byte{0, 255, 0}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tool := listTool(workspace{root: root})
	out, err := tool.Run(t.Context(), json.RawMessage(`{"path":"artifact","size":true}`))
	if err != nil || out != "3 bytes" {
		t.Fatalf("artifact size = %q, %v", out, err)
	}
	for _, path := range []string{".", "../artifact"} {
		if _, err := tool.Run(t.Context(), json.RawMessage(`{"path":`+strconvQuote(path)+`,"size":true}`)); err == nil {
			t.Fatalf("accepted %q as a workspace file", path)
		}
	}
}

func TestACutToolResultCanBeReadWhole(t *testing.T) {
	spill.Use(spill.Dir(t.TempDir()))
	w := workspace{root: t.TempDir()}
	text := strings.Repeat("line of output\n", 5000)
	clipped := spill.Clip(text, MaxToolTextBytes)
	_, rest, _ := strings.Cut(clipped, "is saved at `")
	path, _, _ := strings.Cut(rest, "`")
	out := mustRun(t, w, ReadFileToolName, fmt.Sprintf(`{"path":%q,"offset":4999,"limit":2}`, path))
	if !strings.Contains(out, "line of output") || !strings.Contains(out, "of 5000") {
		t.Fatalf("read of the saved text = %q", out)
	}
	grep := mustRun(t, w, GrepSearchToolName, fmt.Sprintf(`{"pattern":"line of","path":%q}`, path))
	if !strings.Contains(grep, "line of output") {
		t.Fatalf("grep of the saved text = %q", grep)
	}
}

func TestInputReaderIsBoundToOneReview(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review-diff.patch")
	files := map[string]string{path: "first\nsecond\nthird\n"}
	reader := InputReader(files, nil)
	files[path] = "different review"
	read := func(name string) (string, error) {
		return reader.Run(t.Context(), json.RawMessage(fmt.Sprintf(`{"path":%q,"offset":2,"limit":1}`, name)))
	}
	got, err := read(path)
	if err != nil || !strings.Contains(got, "second") || strings.Contains(got, "third") {
		t.Fatalf("%q %v", got, err)
	}
	other := filepath.Join(t.TempDir(), "review-diff.patch")
	if err := os.WriteFile(other, []byte("other review"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := read(other); err == nil || reader.RunImages != nil {
		t.Fatal("reader can access other files")
	}
}

func TestInputReaderDelegatesUnknownPathsToSourceRead(t *testing.T) {
	files := map[string]string{"/runs/run-x/review-diff.patch": "diff\n"}
	var gotPath string
	var gotLine, gotLimit int
	reader := InputReader(files, func(path string, line, limit int) (string, error) {
		gotPath, gotLine, gotLimit = path, line, limit
		return path + ":4: package x", nil
	})
	out, err := reader.Run(t.Context(), json.RawMessage(`{"path":"retry.go","offset":4,"limit":2}`))
	if err != nil || out != "retry.go:4: package x" || gotPath != "retry.go" || gotLine != 4 || gotLimit != 2 {
		t.Fatalf("read_file = %q, %v; sourceRead(%q, %d, %d)", out, err, gotPath, gotLine, gotLimit)
	}
}

func TestGitInspectReadsCommittedTextAndTree(t *testing.T) {
	testkit.RequireGit(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "gone.go"), []byte("package gone\n\n"), 0600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, dir, "add", "-A")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
	if err := os.Remove(filepath.Join(dir, "gone.go")); err != nil {
		t.Fatal(err)
	}
	tool := gitInspectTool(workspace{root: dir})
	for action, want := range map[string]string{"file": "package gone\n\n", "tree": "gone.go"} {
		got, err := tool.Run(t.Context(), json.RawMessage(`{"action":"`+action+`","paths":["gone.go"]}`))
		if err != nil || got != want {
			t.Fatalf("%s=%q %v", action, got, err)
		}
	}
	for _, raw := range []string{`{"action":"file","paths":["../outside"]}`, `{"action":"file","ref":"HEAD:a","paths":["b"]}`, `{"action":"tree","ref":"--help"}`, `{"action":"file"}`} {
		if _, err := tool.Run(t.Context(), json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestFilterGitPatchDropsCombinedDiffOfPrivateFile(t *testing.T) {
	out := strings.Join([]string{
		"diff --cc secrets.json",
		"index 1111111,2222222..0000000",
		"--- a/secrets.json",
		"+++ b/secrets.json",
		"@@@ -1,1 -1,1 +1,3 @@@",
		"++<<<<<<< HEAD",
		" +token=one",
		"++>>>>>>> side",
		"diff --combined kept.go",
		"index 3333333,4444444..0000000",
		"--- a/kept.go",
		"+++ b/kept.go",
		"@@@ -1,1 -1,1 +1,3 @@@",
		"++<<<<<<< HEAD",
		" +package kept",
		"++>>>>>>> side",
		"",
	}, "\n")
	got := filterGitPatch(out, func(path string) bool { return path == "kept.go" })
	if !strings.Contains(got, "kept.go") || strings.Contains(got, "secrets.json") || strings.Contains(got, "token=one") {
		t.Fatalf("filtered combined diff = %q; want kept.go kept and secrets.json dropped", got)
	}
}

func TestFilterGitPatchKeepsAllowedFileWhenHunkDeletesCommentLine(t *testing.T) {
	out := strings.Join([]string{
		"diff --git a/query.sql b/query.sql",
		"index 1111111..2222222 100644",
		"--- a/query.sql",
		"+++ b/query.sql",
		"@@ -1,2 +1 @@",
		"--- comment",
		" select 1;",
		"",
	}, "\n")
	got := filterGitPatch(out, func(path string) bool { return path == "query.sql" })
	if !strings.Contains(got, "select 1;") {
		t.Fatalf("filtered diff = %q; want query.sql kept when a hunk deletes a -- comment line", got)
	}
}

func TestFilterGitPatchKeepsAllowedPathsWithSpacesAndQuotes(t *testing.T) {
	testkit.RequireGit(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	paths := []string{"my file.go"}
	if runtime.GOOS != "windows" {
		paths = append(paths, `weird "quote".go`)
	}
	for _, name := range paths {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("one\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	testkit.Git(t, dir, "add", "-A")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
	for _, name := range paths {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("two\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	allow := func(path string) bool { return slices.Contains(paths, path) }
	out, err := gitInspect(t.Context(), git.Open(dir), gitInspectArgs{Action: "diff"}, allow)
	if err != nil || strings.Count(out, "+two\n") != len(paths) {
		t.Fatalf("filtered diff = %q, %v; want both quoted paths kept", out, err)
	}
}

func TestFilterGitPatchKeepsAllowedQuotedPath(t *testing.T) {
	out := strings.Join([]string{
		`diff --git "a/weird \"quote\".go" "b/weird \"quote\".go"`,
		"index 1111111..2222222 100644",
		`--- "a/weird \"quote\".go"`,
		`+++ "b/weird \"quote\".go"`,
		"@@ -1 +1 @@",
		"-one",
		"+two",
		"diff --git a/secret.json b/secret.json",
		"index 3333333..4444444 100644",
		"--- a/secret.json",
		"+++ b/secret.json",
		"@@ -1 +1 @@",
		"-old",
		"+secret",
		"",
	}, "\n")
	got := filterGitPatch(out, func(path string) bool { return path == `weird "quote".go` })
	if !strings.Contains(got, `+two`) || !strings.Contains(got, `weird \"quote\".go`) || strings.Contains(got, "secret.json") {
		t.Fatalf("filtered quoted diff = %q; want the quoted path kept and secret.json dropped", got)
	}
}

func TestFilterGitPatchFiltersHeaderlessSections(t *testing.T) {
	out := strings.Join([]string{
		"diff --git a/keep.bin b/keep.bin",
		"index 1111111..2222222 100644",
		"Binary files a/keep.bin and b/keep.bin differ",
		"diff --git a/secret.bin b/secret.bin",
		"index 3333333..4444444 100644",
		"Binary files a/secret.bin and b/secret.bin differ",
		"",
	}, "\n")
	got := filterGitPatch(out, func(path string) bool { return path == "keep.bin" })
	if !strings.Contains(got, "keep.bin") || strings.Contains(got, "secret.bin") {
		t.Fatalf("filtered headerless diff = %q; want keep.bin kept and secret.bin dropped", got)
	}
}

func TestFilteredGitInspectShowKeepsDeepPath(t *testing.T) {
	testkit.RequireGit(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	deep := "internal/very/deeply/nested/package/that/will/definitely/exceed/the/stat/summary/width/limit/file.go"
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, deep)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, deep), []byte("package deep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, dir, "add", "-A")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "deep")
	allow := func(path string) bool { return path == deep }
	out, err := gitInspect(t.Context(), git.Open(dir), gitInspectArgs{Action: "show"}, allow)
	if err != nil || !strings.Contains(out, deep) || strings.Contains(out, "...") {
		t.Fatalf("filtered show = %q, %v; want the full deep path shown", out, err)
	}
}

func TestFilteredGitInspectShowOnAnnotatedTagKeepsAllowedFiles(t *testing.T) {
	testkit.RequireGit(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	for name, text := range map[string]string{"keep.go": "package keep\n", "secret.json": "{}\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	testkit.Git(t, dir, "add", "-A")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "tag", "-a", "v1", "-m", "release\twith tab")
	allow := func(path string) bool { return path == "keep.go" }
	out, err := gitInspect(t.Context(), git.Open(dir), gitInspectArgs{Action: "show", Ref: "v1"}, allow)
	if err != nil || !strings.Contains(out, "keep.go") || strings.Contains(out, "secret.json") {
		t.Fatalf("filtered show of an annotated tag = %q, %v; want keep.go kept and secret.json dropped", out, err)
	}
}

func TestFilteredGitInspectDiffStagedBeforeFirstCommit(t *testing.T) {
	testkit.RequireGit(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, dir, "add", "-A")
	allow := func(path string) bool { return path == "main.go" }
	out, err := gitInspect(t.Context(), git.Open(dir), gitInspectArgs{Action: "diff", Staged: true}, allow)
	if err != nil || !strings.Contains(out, "+package main") {
		t.Fatalf("staged diff before first commit = %q, %v; want main.go kept", out, err)
	}
}

func TestFilteredGitInspectDiffIgnoresRepositoryDiffPrefixConfig(t *testing.T) {
	testkit.RequireGit(t)
	for _, cfg := range []struct{ key, value string }{
		{"diff.noprefix", "true"},
		{"diff.mnemonicPrefix", "true"},
		{"diff.srcPrefix", "x/"},
		{"diff.dstPrefix", "y/"},
	} {
		t.Run(cfg.key, func(t *testing.T) {
			dir := t.TempDir()
			testkit.Git(t, dir, "init", "-q")
			for _, name := range []string{"keep.go", "secret.json"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("one\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			testkit.Git(t, dir, "add", "-A")
			testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
			for _, name := range []string{"keep.go", "secret.json"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("two\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			testkit.Git(t, dir, "config", cfg.key, cfg.value)
			allow := func(path string) bool { return path == "keep.go" }
			out, err := gitInspect(t.Context(), git.Open(dir), gitInspectArgs{Action: "diff"}, allow)
			if err != nil || !strings.Contains(out, "+two") || strings.Contains(out, "secret.json") {
				t.Fatalf("%s=%s filtered diff = %q, %v; want keep.go kept and secret.json dropped", cfg.key, cfg.value, out, err)
			}
		})
	}
}

func TestFilteredGitInspectDiffChecksBothEndsOfARange(t *testing.T) {
	testkit.RequireGit(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	file := filepath.Join(dir, "main.go")
	if err := os.WriteFile(file, []byte("package one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, dir, "add", "-A")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
	if err := os.WriteFile(file, []byte("package two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, dir, "add", "-A")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "second")
	allow := func(path string) bool { return path == "main.go" }
	out, err := gitInspect(t.Context(), git.Open(dir), gitInspectArgs{Action: "diff", Ref: "HEAD~1..HEAD"}, allow)
	if err != nil || !strings.Contains(out, "+package two") {
		t.Fatalf("filtered diff HEAD~1..HEAD = %q, %v; want main.go kept", out, err)
	}
	blob := strings.TrimSpace(testkit.Git(t, dir, "rev-parse", "HEAD:main.go"))
	if _, err := gitInspect(t.Context(), git.Open(dir), gitInspectArgs{Action: "diff", Ref: "HEAD.." + blob}, allow); !errors.Is(err, ErrGitInspectPath) {
		t.Fatalf("filtered diff HEAD..blob = %v, want %v", err, ErrGitInspectPath)
	}
}

func TestWaitCommandOutcomeReportsContextErrorBeforeStopping(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, ok, stop, err := waitCommandOutcome(ctx, process.RunResult{}, ctx.Err())
	if ok || stop || !errors.Is(err, context.Canceled) {
		t.Fatalf("waitCommandOutcome = %v, %v, %v; want context.Canceled without stop", ok, stop, err)
	}
}

func TestWaitCommandOutcomeStopsOnProgramStartError(t *testing.T) {
	_, ok, stop, err := waitCommandOutcome(context.Background(), process.RunResult{}, errors.New("exec: not found"))
	if ok || !stop || err != nil {
		t.Fatalf("waitCommandOutcome = %v, %v, %v; want stop with no error", ok, stop, err)
	}
}

func TestWaitCommandOutcomePassesWhenCleanupFailsAfterRun(t *testing.T) {
	detail, ok, stop, err := waitCommandOutcome(context.Background(), process.RunResult{Started: true, Stdout: "ready\n"}, errors.New("cleanup failed"))
	if !ok || stop || err != nil || detail != "ready" {
		t.Fatalf("waitCommandOutcome = %q, %v, %v, %v; want the finished run reported as passing", detail, ok, stop, err)
	}
}

func TestWaitCommandAttemptCountsAttemptTimeoutAsFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pollCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		want := "did not finish within " + defaultWaitAttempt.String()
		detail, ok, stop, err := waitCommandAttempt(pollCtx, time.Second, func(ctx context.Context) (process.RunResult, error) {
			<-ctx.Done()
			return process.RunResult{Started: true, ContextErr: ctx.Err()}, nil
		})
		if err != nil || ok || stop || !strings.Contains(detail, want) {
			t.Fatalf("waitCommandAttempt = %q, %v, %v, %v; want a failed attempt after %s", detail, ok, stop, err, defaultWaitAttempt)
		}
		detail, ok, stop, err = waitCommandAttempt(pollCtx, time.Second, func(ctx context.Context) (process.RunResult, error) {
			<-ctx.Done()
			return process.RunResult{Started: true, ContextErr: ctx.Err(), Stdout: "waiting for server\n"}, nil
		})
		if err != nil || ok || stop || !strings.Contains(detail, want) || !strings.Contains(detail, "waiting for server") {
			t.Fatalf("waitCommandAttempt = %q, %v, %v, %v; want the timeout message with the partial output", detail, ok, stop, err)
		}
	})
}

func TestWaitCommandAttemptOutlastsThePollInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pollCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		detail, ok, stop, err := waitCommandAttempt(pollCtx, time.Second, func(ctx context.Context) (process.RunResult, error) {
			time.Sleep(2 * time.Second)
			if ctx.Err() != nil {
				return process.RunResult{Started: true, ContextErr: ctx.Err()}, nil
			}
			return process.RunResult{Started: true, Stdout: "ready\n"}, nil
		})
		if err != nil || !ok || stop || detail != "ready" {
			t.Fatalf("waitCommandAttempt = %q, %v, %v, %v; want a pass after a 2s check with a 1s poll interval", detail, ok, stop, err)
		}
	})
}

func TestWaitHTTPAttemptOutlastsThePollInterval(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	go func() {
		select {
		case <-started:
			close(release)
		case <-t.Context().Done():
		}
	}()
	out, err := waitHTTP(t.Context(), waitArgs{URL: server.URL}, time.Nanosecond, 5*time.Second)
	if err != nil || !strings.Contains(out, "It is so") {
		t.Fatalf("waitHTTP = %q, %v; want a pass when the answer takes longer than the poll interval", out, err)
	}
}

func TestWaitAttemptNeverFollowsThePollInterval(t *testing.T) {
	if got := waitAttempt(time.Second); got != defaultWaitAttempt {
		t.Fatalf("waitAttempt(1s) = %s, want %s", got, defaultWaitAttempt)
	}
	if got := waitAttempt(time.Minute); got != time.Minute {
		t.Fatalf("waitAttempt(1m) = %s, want 1m", got)
	}
}

func TestWaitCommandAttemptKeepsPollTimeoutError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pollCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		_, ok, stop, err := waitCommandAttempt(pollCtx, time.Second, func(ctx context.Context) (process.RunResult, error) {
			<-ctx.Done()
			return process.RunResult{Started: true, ContextErr: ctx.Err()}, nil
		})
		if ok || stop || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waitCommandAttempt = %v, %v, %v; want the poll deadline kept", ok, stop, err)
		}
	})
}

func TestWaitCommandArgsRejectsNonShDialect(t *testing.T) {
	if _, err := waitCommandArgs(localshell.Command{Dialect: shell.PowerShell, Args: []string{"powershell", "-Command", "x"}}); !errors.Is(err, ErrWaitShell) {
		t.Fatalf("err = %v, want ErrWaitShell", err)
	}
}

func TestWaitCommandRetriesAfterNonzeroExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		started := time.Now()
		result, err := probe.Poll(t.Context(), probe.PollConfig{Interval: time.Second, Timeout: 3 * time.Second}, func(attemptCtx context.Context) (string, bool, bool, error) {
			attempts++
			code := 1
			if attempts > 1 {
				code = 0
			}
			return waitCommandOutcome(attemptCtx, process.RunResult{Code: code}, nil)
		})
		out, reportErr := waitReport("test -f ready", started, result, err)
		if reportErr != nil || !strings.Contains(out, "2 attempts") {
			t.Fatalf("waitReport = %q, %v; want a pass on the second attempt", out, reportErr)
		}
	})
}

func TestWaitReportTimesOutAfterCommandFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		result, err := probe.Poll(t.Context(), probe.PollConfig{Interval: time.Second, Timeout: time.Second}, func(attemptCtx context.Context) (string, bool, bool, error) {
			return waitCommandOutcome(attemptCtx, process.RunResult{Code: 1}, nil)
		})
		_, reportErr := waitReport("false", started, result, err)
		if !errors.Is(reportErr, ErrWaitTimeout) {
			t.Fatalf("waitReport error = %v, want ErrWaitTimeout", reportErr)
		}
	})
}

func TestDecodeArgsListsAcceptedJSONNames(t *testing.T) {
	var args struct {
		Input struct {
			Path   string `json:"path"`
			Offset int    `json:"startLine,omitempty"`
			Ignore bool   `json:"-"`
		} `json:"input"`
	}
	err := DecodeArgs(json.RawMessage(`{"input":{"start":2}}`), &args)
	if err == nil || !strings.Contains(err.Error(), `unknown field "start"`) || !strings.Contains(err.Error(), "valid fields: path, startLine") || strings.Contains(err.Error(), "Ignore") {
		t.Fatalf("unknown field diagnostic = %v", err)
	}
	if err := DecodeArgs(json.RawMessage(`{"input":{"startLine":2}}`), &args); err != nil || args.Input.Offset != 2 {
		t.Fatalf("accepted field = %+v, %v", args, err)
	}
	if err := DecodeArgs(json.RawMessage(`{"input":{"startLine":"invalid"}}`), &args); err == nil || strings.Contains(err.Error(), "valid fields") {
		t.Fatalf("type error = %v", err)
	}
}

func TestGrepSearchClampsLargeContext(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sample.txt"), []byte("outside\nbefore\n1\n2\n3\n4\nneedle\n1\n2\n3\n4\nafter\noutside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := grepSearchTool(workspace{root: root})
	out, _, err := tool.Call(t.Context(), json.RawMessage(`{"pattern":"needle","context":15}`))
	if err != nil || !strings.Contains(out, "before") || !strings.Contains(out, "after") || strings.Contains(out, "outside") {
		t.Fatalf("large context = %q, %v", out, err)
	}
}

func TestASubmitDescriptionNamesTheHeadingsAndValueItsSchemaAsksFor(t *testing.T) {
	value, err := contract.Parse([]byte(`{"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}
	got := submitTool(spec.Schema{Name: "plan", Headings: []string{"Changes", "Checks"}, Value: value}).Description.String()
	want := "non-empty `## Changes`, `## Checks` section; its value, when sent, must match the value schema and"
	if !strings.Contains(got, want) {
		t.Errorf("description %q, want %q since the schema has headings and a value", got, want)
	}
}

func TestASubmitDescriptionAsksForNoHeadingOrValueItsSchemaLacks(t *testing.T) {
	got := submitTool(spec.Schema{Name: "plan"}).Description.String()
	want := "accepts it; no headings are required and the outcome"
	if !strings.Contains(got, want) {
		t.Errorf("description %q, want %q since the schema has no heading and no value", got, want)
	}
}

type stalledWriter struct {
	stalled func()
	release chan struct{}
}

func (w stalledWriter) Write(p []byte) (int, error) {
	w.stalled()
	<-w.release
	return len(p), nil
}

func TestABackgroundJobStaysLockableWhileItsCommandIsWaitedFor(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stalled, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	cmd := exec.Command(executable, "-test.run=^$")
	cmd.Stdout = stalledWriter{stalled: sync.OnceFunc(func() { close(stalled) }), release: release}
	env, marker := process.Mark(nil)
	cmd.Env = env
	process.PrepareCmd(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	job := &backgroundJob{cmd: cmd, marker: marker, watch: process.WatchMemory(cmd.Process.Pid, cmd.Process.Kill), done: make(chan struct{})}
	go job.reap()
	t.Cleanup(func() {
		unblock()
		<-job.done
	})
	deadline := time.After(30 * time.Second)
	select {
	case <-stalled:
	case <-deadline:
		t.Fatal("expected the child to print, so that the wait for it has output to drain")
	}
	for process.Alive(cmd.Process.Pid) {
		select {
		case <-deadline:
			t.Fatal("expected the child to be reaped, so that reap is known to be inside cmd.Wait")
		default:
			runtime.Gosched()
		}
	}
	if !job.mu.TryLock() {
		t.Fatal("expected the job lock to be free during cmd.Wait, so that report, stop and list do not block on a running command")
	}
	job.mu.Unlock()
	unblock()
	<-job.done
	if !job.reaped || job.failure != nil {
		t.Fatalf("reaped = %v, failure = %v; expected a reaped job without failure after a clean exit", job.reaped, job.failure)
	}
}

func TestDeferredLoaderDescriptionsKeepTheirPromptSource(t *testing.T) {
	loaders := (&Loop{}).deferTools([]Tool{{Name: "rare", Parameters: json.RawMessage(`{"type":"object"}`), Deferred: true}})
	if len(loaders) != 2 {
		t.Fatalf("loaders = %d, want load_tool and run_tool since one tool is deferred", len(loaders))
	}
	for _, loader := range loaders {
		if len(loader.Description.Sources()) == 0 {
			t.Errorf("%s description %q has no prompt source, want one so the prompt checks cover it", loader.Name, loader.Description)
		}
	}
}
