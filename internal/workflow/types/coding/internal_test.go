package coding

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/checks"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

var Inventory = (Deps).inventory

var ImplementerOverloadBackoff = &implementerOverloadBackoff

var WalkImplementer = (*ImplementWorker).walk

func TestFastUntrackedEntries(t *testing.T) {
	entries := []fastStatusEntry{
		{code: " M", path: "a.txt"},
		{code: "R ", path: "new\tname.txt", orig: "old\nname.txt"},
		{code: "??", path: "quote\"file.txt"},
	}
	if got := fastUntrackedPaths(entries); !slices.Equal(got, []string{"quote\"file.txt"}) {
		t.Fatalf("fastUntrackedPaths = %v", got)
	}
	if got := fastNewUntracked(entries, []string{"quote\"file.txt"}); len(got) != 0 {
		t.Fatalf("fastNewUntracked = %v, want none", got)
	}
}

func TestFastRenderEntryQuotesControlCharacters(t *testing.T) {
	entries := []fastStatusEntry{
		{code: "M", path: "plain.txt"},
		{code: "R100", path: "new\nname.txt", orig: "old\tname.txt"},
		{code: "M", path: "café.txt"},
	}
	lines := fastRenderEntries(entries)
	want := []string{
		"M\tplain.txt",
		"R100\t" + strconv.Quote("old\tname.txt") + " -> " + strconv.Quote("new\nname.txt"),
		"M\tcafé.txt",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("fastRenderEntries = %#v, want %#v", lines, want)
	}
}

func TestFastWindowDiffAndApply(t *testing.T) {
	window := fastWindows{Fingerprints: map[string]string{"edit.go": "a", "gone.go": "b"}, Open: fastWindowShell}
	next := fastSnapshotData{Fingerprints: map[string]string{"edit.go": "c", "new.go": "d"}}
	fastWindowApply(&window, next, fastWindowImplement)
	if got := window.Changed["edit.go"]; !slices.Equal(got, []string{fastWindowShell}) {
		t.Fatalf("edit.go windows = %v", got)
	}
	if got := window.Changed["gone.go"]; !slices.Equal(got, []string{fastWindowShell}) {
		t.Fatalf("gone.go windows = %v", got)
	}
	if got := window.Changed["new.go"]; !slices.Equal(got, []string{fastWindowShell}) {
		t.Fatalf("new.go windows = %v", got)
	}
	if window.Open != fastWindowImplement {
		t.Fatalf("open = %q, want %q", window.Open, fastWindowImplement)
	}
	fastWindowApply(&window, next, fastWindowIdle)
	if got := window.Changed["edit.go"]; !slices.Equal(got, []string{fastWindowShell}) {
		t.Fatalf("edit.go windows after an unchanged snapshot = %v", got)
	}
}

func TestFastWindowApplyIgnoresTruncatedAbsences(t *testing.T) {
	window := fastWindows{Fingerprints: map[string]string{"a.go": "a"}, Truncated: true, Open: fastWindowShell}
	next := fastSnapshotData{Fingerprints: map[string]string{"b.go": "b"}, Truncated: true}
	fastWindowApply(&window, next, fastWindowIdle)
	if len(window.Changed) != 0 {
		t.Fatalf("truncated snapshots changed %v, want none", window.Changed)
	}
	if !window.Truncated {
		t.Fatal("window truncation was not carried forward")
	}
	next = fastSnapshotData{Fingerprints: map[string]string{"b.go": "b"}}
	fastWindowApply(&window, next, fastWindowIdle)
	if len(window.Changed) != 0 {
		t.Fatalf("a complete snapshot after a truncated one changed %v, want none", window.Changed)
	}
	if window.Truncated {
		t.Fatal("window truncation was not cleared")
	}
	window.Open = fastWindowShell
	next = fastSnapshotData{Fingerprints: map[string]string{"b.go": "b", "c.go": "c"}}
	fastWindowApply(&window, next, fastWindowIdle)
	if got := window.Changed["c.go"]; !slices.Equal(got, []string{fastWindowShell}) {
		t.Fatalf("c.go windows = %v, want the shell window once both snapshots are complete", got)
	}
}

func TestFastAttributorEditAndQuietWindowsMix(t *testing.T) {
	attrib := fastAttributor{
		touched: map[string]bool{"mixed.go": true},
		windows: map[string][]string{"mixed.go": {fastWindowEdit, fastWindowIdle}},
	}
	got := attrib.label("mixed.go")
	if got != " (mixed: changed by the run and while the agent was idle; confirm before reverting)" {
		t.Fatalf("label = %q, want the mixed label", got)
	}
}

func TestFeedSummaryClipsLongDetail(t *testing.T) {
	long := fmt.Sprintf("%0400d", 0)
	got := feedSummary(errors.New(long), adapter.Result{})
	if got == "failed"+": "+long {
		t.Fatalf("detail was not clipped: %d chars", len(got))
	}
	if len([]rune(got)) > 200 {
		t.Fatalf("clipped summary = %d runes", len([]rune(got)))
	}
}

func TestImplementFeedSummary(t *testing.T) {
	cases := []struct {
		name   string
		result ImplementResult
		err    error
		want   string
	}{
		{name: "done", result: ImplementResult{OK: true}, want: worker.Done},
		{name: "failed with error", err: errors.New("worker crashed"), want: "failed" + ": worker crashed"},
		{name: "cancelled", err: context.Canceled, want: worker.Killed},
		{name: "timed out", err: context.DeadlineExceeded, want: worker.Killed},
		{name: "killed", result: ImplementResult{Killed: true}, want: worker.Killed},
		{name: "not ok", result: ImplementResult{Error: "overloaded"}, want: "failed" + ": overloaded"},
		{name: "not ok without error", result: ImplementResult{}, want: "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := implementFeedSummary(tc.result, tc.err); got != tc.want {
				t.Fatalf("implementFeedSummary = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDepsMountIsScopedToTheRun(t *testing.T) {
	agentDir := t.TempDir()
	store, err := workflow.Open(agentDir, Contracts())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	deps := Deps{Store: store}
	if deps.mount("") != nil {
		t.Fatal("a mount without a run id must be absent")
	}
	id := "run-abc123"
	other := "run-other1"
	for path, body := range map[string]string{
		filepath.Join(store.RunDir(id), "task.md"):         "alpha\n",
		filepath.Join(store.RunDir(other), "task.md"):      "omega\n",
		filepath.Join(store.RunDir(other), "cwd.txt"):      t.TempDir(),
		filepath.Join(store.Workspace(), "stages", "x.md"): "contract\n",
	} {
		if err := store.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mount := deps.mount(id)
	if mount == nil || mount.Prefix != store.RunDir(id) {
		t.Fatalf("mount = %+v, want the run directory %q", mount, store.RunDir(id))
	}
	data, err := fs.ReadFile(mount.FS, "task.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "alpha\n" {
		t.Fatalf("mounted task = %q", data)
	}
	for _, name := range []string{"../" + other + "/task.md", "../stages/x.md", "../../workflow-store.db"} {
		if _, err := fs.ReadFile(mount.FS, name); err == nil {
			t.Fatalf("the run mount served %q", name)
		}
	}
}

// TestWindowWorkflowLinesStripsCRLF pins the Windows line-ending handling: a file
// checked out with CRLF must read back as LF terminated tool output, otherwise
// every line carries a trailing `\r` that breaks anchored patterns and makes
// line comparison against CRLF-free expectations fail.
func TestWindowWorkflowLinesStripsCRLF(t *testing.T) {
	text := "first\r\nsecond\r\nthird\r\n"
	if got := windowWorkflowLines(text, 1, 0); got != "first\nsecond\nthird\n" {
		t.Fatalf("windowWorkflowLines = %q", got)
	}
	if got := windowWorkflowLines(text, 2, 1); got != "second" {
		t.Fatalf("window windowWorkflowLines = %q", got)
	}
	if got := windowWorkflowLines("only-cr\r", 1, 0); got != "only-cr" {
		t.Fatalf("trailing CR = %q", got)
	}
	if strings.Contains(windowWorkflowLines(text, 1, 0), "\r") {
		t.Fatal("a carriage return survived")
	}
}

type wtRunner struct {
	result adapter.Result
	err    error
}

func (r wtRunner) Run(context.Context, string, []string, adapter.RunOpts, func(string)) (adapter.Result, error) {
	return r.result, r.err
}

func wtWrite(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func wtWalk(t *testing.T, root string) []string {
	t.Helper()
	var rels []string
	if err := walkSources(context.Background(), root, func(rel string) error {
		rels = append(rels, rel)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(rels)
	return rels
}

func TestDiscoveryRootFallsBackWithoutGit(t *testing.T) {
	root := t.TempDir()
	abs, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := discoveryRoot(context.Background(), wtRunner{result: adapter.Result{Code: 128, Stderr: "fatal: not a git repository"}}, root); got != abs {
		t.Fatalf("discoveryRoot = %q, want %q", got, abs)
	}
	if got := discoveryRoot(context.Background(), wtRunner{err: errors.New("git missing")}, root); got != abs {
		t.Fatalf("discoveryRoot after runner error = %q, want %q", got, abs)
	}
	if got := discoveryRoot(context.Background(), nil, root); got != abs {
		t.Fatalf("discoveryRoot without a runner = %q, want %q", got, abs)
	}
}

func TestWalkSourcesSkipsSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	wtWrite(t, outside, "leak.go", "package leak\n")
	wtWrite(t, root, "real.go", "package real\n")
	if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "leak.go"), filepath.Join(root, "linked.go")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got, want := wtWalk(t, root), []string{"real.go"}; !slices.Equal(got, want) {
		t.Fatalf("walkSources = %v, want %v", got, want)
	}
	if _, err := readSource(root, "linked.go"); err == nil {
		t.Fatal("readSource must not follow a symlink outside the root")
	}
	if _, err := readSource(root, filepath.Join("linked", "leak.go")); err == nil {
		t.Fatal("readSource must not follow a symlinked directory outside the root")
	}
}

func TestReadSourceRejectsBinaryAndOversize(t *testing.T) {
	root := t.TempDir()
	wtWrite(t, root, "text.go", "package text\n")
	wtWrite(t, root, "binary.go", "package x\x00\n")
	wtWrite(t, root, "big.go", strings.Repeat("x", sourceReadLimit+1))
	if data, err := readSource(root, "text.go"); err != nil || string(data) != "package text\n" {
		t.Fatalf("readSource = %q (%v)", data, err)
	}
	if _, err := readSource(root, "binary.go"); err == nil {
		t.Fatal("binary data must be rejected")
	}
	if _, err := readSource(root, "big.go"); err == nil {
		t.Fatal("oversize data must be rejected")
	}
	if _, err := readSource(root, "missing.go"); err == nil {
		t.Fatal("a missing file must be rejected")
	}
}

// TestWorkerToolsReadMemoryButNeverWriteIt guards the delegated-pass contract:
// scouts and implementers get a read-only tool set and the bounded memory slice,
// so a worker can never curate persistent memory.
func TestWorkerToolsReadMemoryButNeverWriteIt(t *testing.T) {
	agentDir := t.TempDir()
	store, err := memory.Open(agentDir, memory.RepoIdentity{ID: "testrepo01", CanonicalRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.SetInstructions(memory.ScopeRepo, "Always run gofmt."); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRule(memory.ScopeRepo, memory.Rule{Name: "tests", Globs: []string{"**/*_test.go"}, Content: "table tests only"}); err != nil {
		t.Fatal(err)
	}

	tools := implementerTools(t.TempDir(), store, nil)
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	if !slices.Contains(names, ToolMemoryRead) {
		t.Fatalf("implementer tools = %v, want memory_read", names)
	}
	if slices.Contains(names, ToolMemoryWrite) {
		t.Fatalf("implementer tools = %v, want no memory_write", names)
	}
	// A nil store leaves the tool set untouched.
	for _, tool := range implementerTools(t.TempDir(), nil, nil) {
		if tool.Name == ToolMemoryRead {
			t.Fatal("a pass without a store must not advertise memory_read")
		}
	}

	block := workerMemoryBlock(store, []string{"internal/endmin/store_test.go"})
	if !strings.Contains(block, "table tests only") {
		t.Fatalf("worker block = %q, want the matching rule", block)
	}
	if !strings.Contains(block, "<persistent-memory>") || len(block) > memory.BudgetWorker {
		t.Fatalf("worker block = %d bytes, want a bounded <persistent-memory> block", len(block))
	}
	if other := workerMemoryBlock(store, []string{"internal/endmin/store.go"}); strings.Contains(other, "table tests only") {
		t.Fatalf("a non-matching pass must not get the rule: %q", other)
	}
}

func TestScoutRejectsHiddenAndIgnoredPaths(t *testing.T) {
	root := t.TempDir()
	wtWrite(t, root, ".git/config", "[core]\n")
	wtWrite(t, root, "node_modules/x.js", "module.exports = 1\n")
	wtWrite(t, root, ".env", "SECRET=1\n")
	wtWrite(t, root, "visible.go", "package visible\n")
	ctx := context.Background()
	if _, err := ScoutRead(ctx, root, ".git/config", 1, 1); err == nil || err.Error() != ErrScoutReadPath {
		t.Fatalf("ScoutRead(.git/config) = %v", err)
	}
	for _, path := range []string{".git/config", "node_modules/x.js", ".env"} {
		if _, err := ScoutSearch(ctx, root, "SECRET", filepath.Dir(path)); err == nil || err.Error() != ErrScoutScope {
			t.Fatalf("ScoutSearch(%q) = %v", path, err)
		}
	}
	files, err := ScoutFiles(ctx, root, "")
	if err != nil || files != "visible.go" {
		t.Fatalf("ScoutFiles = %q (%v)", files, err)
	}
}

func TestAPassingCheckListsNoStackFrames(t *testing.T) {
	frames := []checks.Frame{{File: "a_test.go", Line: 12}, {File: "b_test.go", Line: 40}}
	report := checks.Report{Results: []checks.Result{
		{Name: "go-test", Passed: true, Frames: frames},
		{Name: "go-vet", Passed: false, Frames: frames[:1]},
	}}
	summary := evidenceSummary(evidenceRecord{ID: "ev-1", Kind: "check"}, report, nil)
	if got := strings.Count(summary, "- frame "); got != 1 {
		t.Fatalf("summary lists %d frames, want only the failing check's one:\n%s", got, summary)
	}
}

func TestAPassThatChangedGoAfterItsLastPassingCheckIsSentBackOnce(t *testing.T) {
	g := &goChecked{}
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: toolloop.EditFileToolName, Text: `{"path":"a.go","old":"x","new":"y"}`})
	if g.problem() == nil {
		t.Fatal("an unchecked Go edit was not sent back")
	}
	if g.problem() != nil {
		t.Fatal("it was sent back twice")
	}
	g = &goChecked{}
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: toolloop.EditFileToolName, Text: `{"path":"a.go"}`})
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, Name: toolloop.GoCheckToolName, Text: "go build ./...: pass"})
	if g.problem() != nil {
		t.Fatal("a checked edit was sent back")
	}
	g = &goChecked{}
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: toolloop.EditFileToolName, Text: `{"path":"a.go"}`})
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, Name: toolloop.GoCheckToolName, Text: "go test ./...: FAIL\n--- FAIL: TestX"})
	if g.problem() == nil {
		t.Fatal("a failing check counted as passing")
	}
}

func TestCodeToolSpansConfirmCitations(t *testing.T) {
	evidence := map[string]bool{}
	collectSpanEvidence("internal/workflow/workflow.go:345-348 func workflow.briefHash\n"+
		"internal/workflow/types/coding/verify.go\n  L43-87 method Engine.verifyHandoff\n[1 of 1 symbols shown]\n", evidence)
	report := "`internal/workflow/workflow.go:345-348`, `internal/workflow/types/coding/verify.go:43-87`, `internal/workflow/types/coding/verify.go:60`"
	want := "`internal/workflow/workflow.go:345-348`, `internal/workflow/types/coding/verify.go:43-87`, `internal/workflow/types/coding/verify.go (line unverified)`"
	if got := VerifyCitations(report, evidence); got != want {
		t.Fatalf("VerifyCitations = %q, want %q", got, want)
	}
}
