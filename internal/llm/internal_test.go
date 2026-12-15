package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestArgKeysMatchSchemas(t *testing.T) {
	w := workspace{root: t.TempDir()}
	cases := []struct {
		name     string
		keys     []string
		required []string
	}{
		{ReadFileToolName, ReadFileArgKeys, ReadFileRequiredKeys},
		{EditFileToolName, EditFileArgKeys, EditFileRequiredKeys},
		{GlobFilesToolName, GlobFilesArgKeys, GlobFilesRequiredKeys},
		{GrepSearchToolName, GrepSearchArgKeys, GrepSearchRequiredKeys},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var schema struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			}
			if err := json.Unmarshal(toolFor(t, w, tc.name).Parameters, &schema); err != nil {
				t.Fatalf("%s schema: %v", tc.name, err)
			}
			properties := make([]string, 0, len(schema.Properties))
			for key := range schema.Properties {
				properties = append(properties, key)
			}
			want := slices.Clone(tc.keys)
			slices.Sort(properties)
			slices.Sort(want)
			if !slices.Equal(properties, want) {
				t.Fatalf("%s properties = %v, want %v", tc.name, properties, want)
			}
			if !slices.Equal(schema.Required, tc.required) {
				t.Fatalf("%s required = %v, want %v", tc.name, schema.Required, tc.required)
			}
		})
	}
}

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

func TestApplyEditsIsLinear(t *testing.T) {
	var builder strings.Builder
	for range 20000 {
		builder.WriteString("x\n")
	}
	content := builder.String()
	offsets := matchOffsets(content, "x")
	if len(offsets) != 20000 {
		t.Fatalf("offsets = %d", len(offsets))
	}
	updated, changes := applyEdits(content, "x", "y", offsets)
	if len(changes) != 20000 {
		t.Fatalf("changes = %d", len(changes))
	}
	if strings.Contains(updated, "x") || strings.Count(updated, "y\n") != 20000 {
		t.Fatalf("updated content is wrong")
	}
	for index, change := range changes {
		if change.oldStart != index || change.oldEnd != index || change.newStart != index || change.newEnd != index {
			t.Fatalf("change %d = %+v", index, change)
		}
	}
}

func TestRunMountIsScopedToOneRun(t *testing.T) {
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

func TestReadFileStopsScanningMidLine(t *testing.T) {
	root := t.TempDir()
	w := workspace{root: root}
	content := strings.Repeat("r", maxReadFileScanBytes+(1<<20))
	if err := os.WriteFile(filepath.Join(root, "huge.txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, w, ReadFileToolName, `{"path":"huge.txt"}`)
	if !strings.Contains(out, "of ≥1 ") {
		t.Fatalf("footer = %q", out[len(out)-160:])
	}
	if !strings.Contains(out, "truncated: line-width]") {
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

func TestReadFileContentOffsetPastEOFPrintsAZeroSpan(t *testing.T) {
	out := readContent(t, "a\nb\n", 4, readFileArgs{Offset: 5, Limit: 10})
	// The range would read as "5-0" without the guard, so the footer reports the
	// empty span as a plain zero.
	if want := "[lines 0 of 2 | bytes shown 0 of 4 | truncated: none]"; out != want {
		t.Fatalf("output = %q, want %q", out, want)
	}
}

func TestReadFileContentUnknownSizeReportsBytesRead(t *testing.T) {
	out := readContent(t, "abc\n", -1, readFileArgs{Offset: 1, Limit: 10})
	if footer := footerOf(out); !strings.Contains(footer, "bytes shown 3 of 4") {
		t.Fatalf("footer = %q, want the 3 of 4 bytes actually read", footer)
	}
}

func TestReadFileContentStripsCarriageReturns(t *testing.T) {
	out := readContent(t, "foo\r\nbar\r\n", 10, readFileArgs{Offset: 1, Limit: 10})
	body := strings.TrimSuffix(out, "\n"+footerOf(out))
	if strings.Contains(body, "\r") {
		t.Fatalf("body = %q, want the carriage returns stripped", body)
	}
	if want := "     1\tfoo\n     2\tbar"; body != want {
		t.Fatalf("body = %q, want %q", body, want)
	}
	if footer := footerOf(out); !strings.Contains(footer, "bytes shown 6 of 10") {
		t.Fatalf("footer = %q, want 6 bytes of line content", footer)
	}
}

func TestReadFileContentPrefersTheLineReasonOverLineWidth(t *testing.T) {
	long := strings.Repeat("a", maxReadFileLineBytes+10)
	content := long + "\nsecond\n"
	// Limit 1 caps the output before the byte budget fills, so the leftover lines
	// are what truncate the read even though line 1 was also width clipped.
	out := readContent(t, content, int64(len(content)), readFileArgs{Offset: 1, Limit: 1})
	footer := footerOf(out)
	if !strings.Contains(footer, "truncated: lines]") {
		t.Fatalf("footer = %q, want the lines reason", footer)
	}
	if !strings.Contains(footer, "of 2 ") || !strings.Contains(footer, "lines 1-1 of 2") {
		t.Fatalf("footer = %q, want the full line count", footer)
	}
	if !strings.Contains(out, long[:maxReadFileLineBytes]) {
		t.Fatal("the first line was not rendered up to the width cap")
	}
	// The width cap still applies to the rendered line, it just does not decide
	// the truncation reason.
	if strings.Contains(out, long) {
		t.Fatal("the first line was not width clipped")
	}
}

func TestReadFileContentPrefersTheByteReasonAndMarksAScanCutOff(t *testing.T) {
	// Every line sits at the width cap, so each one costs the budget about 2 KiB
	// and the 48 KiB budget runs out long before the 60 available lines do.
	line := strings.Repeat("b", maxReadFileLineBytes)
	var builder strings.Builder
	for range 60 {
		builder.WriteString(line)
		builder.WriteString("\n")
	}
	content := builder.String()
	if len(content) <= maxReadFileOutputBytes {
		t.Fatalf("input = %d bytes, want more than the %d-byte output budget", len(content), maxReadFileOutputBytes)
	}
	out := readContent(t, content, int64(len(content)), readFileArgs{Offset: 1, Limit: 30})
	footer := footerOf(out)
	if !strings.Contains(footer, "truncated: bytes]") {
		t.Fatalf("footer = %q, want the bytes reason to win over line-width and lines", footer)
	}
	// The scan stopped early, so the line total is a lower bound rather than a
	// number the read never verified.
	if !strings.Contains(footer, "of ≥") {
		t.Fatalf("footer = %q, want a ≥ marker on the line total", footer)
	}
	if len(out) > maxReadFileOutputBytes+maxReadFileLineBytes {
		t.Fatalf("output = %d bytes, want it bounded by the budget", len(out))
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

func TestEnqueueRefusesCallsOnceStopped(t *testing.T) {
	s := &server{calls: map[string]*pendingCall{}, stopped: true}
	var cancel context.CancelFunc
	s.ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	call := &pendingCall{id: json.RawMessage(`1`), name: "late", args: json.RawMessage(`{}`)}
	s.enqueue(call)
	if call.ctx == nil || call.ctx.Err() == nil {
		t.Fatal("a call enqueued after Serve stopped must be cancelled")
	}
	if len(s.calls) != 0 || len(s.queue) != 0 || s.running {
		t.Fatalf("calls = %d queue = %d running = %v, want nothing scheduled", len(s.calls), len(s.queue), s.running)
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
