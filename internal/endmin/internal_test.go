package endmin

import (
	"context"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var Inventory = (Deps).inventory

var ImplementerOverloadBackoff = &implementerOverloadBackoff

var WalkImplementer = (*ImplementWorker).walk

func TestFastParseStatusZ(t *testing.T) {
	out := " M a.txt\x00R  new\tname.txt\x00old\nname.txt\x00A  café \"quoted\".txt\x00?? quote\"file.txt\x00"
	entries := fastParseStatusZ(out)
	want := []fastStatusEntry{
		{code: " M", path: "a.txt"},
		{code: "R ", path: "new\tname.txt", orig: "old\nname.txt"},
		{code: "A ", path: "café \"quoted\".txt"},
		{code: "??", path: "quote\"file.txt"},
	}
	if !slices.Equal(entries, want) {
		t.Fatalf("fastParseStatusZ = %#v, want %#v", entries, want)
	}
	if got := fastUntrackedPaths(entries); !slices.Equal(got, []string{"quote\"file.txt"}) {
		t.Fatalf("fastUntrackedPaths = %v", got)
	}
	if got := fastNewUntracked(entries, []string{"quote\"file.txt"}); len(got) != 0 {
		t.Fatalf("fastNewUntracked = %v, want none", got)
	}
}

func TestFastParseNameStatusZ(t *testing.T) {
	out := "M\x00a.txt\x00R100\x00old\tname.txt\x00new\nname.txt\x00A\x00café \"quoted\".txt\x00"
	entries := fastParseNameStatusZ(out)
	want := []fastStatusEntry{
		{code: "M", path: "a.txt"},
		{code: "R100", path: "new\nname.txt", orig: "old\tname.txt"},
		{code: "A", path: "café \"quoted\".txt"},
	}
	if !slices.Equal(entries, want) {
		t.Fatalf("fastParseNameStatusZ = %#v, want %#v", entries, want)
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

func TestFastSnapshotFileReusesAnUnchangedStatKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "retry.go")
	if err := os.WriteFile(path, []byte("package retry\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hash, ok := fastHashFile(path)
	if !ok {
		t.Fatal("hash failed")
	}
	if err := os.WriteFile(path, []byte("package other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sameInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	statKey := fmt.Sprintf("size:%d:%d", sameInfo.Size(), sameInfo.ModTime().UnixNano())
	previous := fastWindows{Fingerprints: map[string]string{"retry.go": hash}, Stats: map[string]string{"retry.go": statKey}}
	fingerprint, _ := fastSnapshotFile(path, "retry.go", previous, sameInfo)
	if fingerprint != hash {
		t.Fatalf("fingerprint = %q, want the reused %q", fingerprint, hash)
	}
	changed := previous
	changed.Stats = map[string]string{"retry.go": "size:1:1"}
	fingerprint, _ = fastSnapshotFile(path, "retry.go", changed, sameInfo)
	if fingerprint == hash {
		t.Fatalf("fingerprint = %q, want a fresh hash after the stat key changed", fingerprint)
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

func TestFeedSummary(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		result Result
		want   string
	}{
		{name: "done", result: Result{Code: 0}, want: FeedDone},
		{name: "failed with error", err: errors.New("discovery needs a commit"), want: FeedFailed + ": discovery needs a commit"},
		{name: "failed with code and stderr", result: Result{Code: 2, Stderr: "429 quota\n"}, want: FeedFailed + ": 429 quota"},
		{name: "failed with code only", result: Result{Code: 1}, want: FeedFailed},
		{name: "killed", result: Result{Killed: true, Code: 137}, want: FeedKilled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := feedSummary(tc.err, tc.result); got != tc.want {
				t.Fatalf("feedSummary = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFeedSummaryClipsLongDetail(t *testing.T) {
	long := fmt.Sprintf("%0400d", 0)
	got := feedSummary(errors.New(long), Result{})
	if got == FeedFailed+": "+long {
		t.Fatalf("detail was not clipped: %d chars", len(got))
	}
	if len([]rune(got)) > len(FeedFailed)+2+clipWidth {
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
		{name: "done", result: ImplementResult{OK: true}, want: FeedDone},
		{name: "failed with error", err: errors.New("worker crashed"), want: FeedFailed + ": worker crashed"},
		{name: "cancelled", err: context.Canceled, want: FeedKilled},
		{name: "timed out", err: context.DeadlineExceeded, want: FeedKilled},
		{name: "killed", result: ImplementResult{Killed: true}, want: FeedKilled},
		{name: "not ok", result: ImplementResult{Error: "overloaded"}, want: FeedFailed + ": overloaded"},
		{name: "not ok without error", result: ImplementResult{}, want: FeedFailed},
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
	store, err := workflow.Open(agentDir)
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

func TestReadSkillFileIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "SKILL.md")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(4 * skillFileLimit); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte("---\nname: big\ndescription: big skill\n---\n"), 0); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := readSkillFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != skillFileLimit {
		t.Fatalf("read %d bytes, want the %d byte cap", len(data), skillFileLimit)
	}
}

type stubSkillSource struct {
	roots     []string
	allowlist []string
}

func (s stubSkillSource) SkillRoots() []string { return s.roots }

func (s stubSkillSource) SkillAllowlist() []string { return s.allowlist }

func writeSkill(t *testing.T, root, name, body string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestScoutSkillWithUsesTheSource(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, root, "golang", "---\nname: golang\ndescription: Go style\n---\n# Go\n")
	other := t.TempDir()
	writeSkill(t, other, "react", "---\nname: react\ndescription: React\n---\n")
	t.Setenv(skillRootsEnv, other)
	t.Setenv(skillAllowlistEnv, "react")

	source := stubSkillSource{roots: []string{root}, allowlist: []string{"golang"}}
	got, err := ScoutSkillWith(source, "golang", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "golang/SKILL.md:1: ---") {
		t.Fatalf("skill = %q", got)
	}
	if _, err := ScoutSkillWith(source, "react", "", 0, 0); err == nil || err.Error() != ErrScoutSkillName {
		t.Fatalf("err = %v, want the source allowlist rejection", err)
	}
	if _, err := ScoutSkillWith(stubSkillSource{roots: []string{other}}, "golang", "", 0, 0); err == nil || err.Error() != ErrScoutSkillName {
		t.Fatalf("err = %v, want the source roots to be used", err)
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
	result Result
	err    error
}

func (r wtRunner) Run(context.Context, string, []string, RunOpts, func(string)) (Result, error) {
	return r.result, r.err
}

func wtGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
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
	if got := discoveryRoot(context.Background(), wtRunner{result: Result{Code: 128, Stderr: "fatal: not a git repository"}}, root); got != abs {
		t.Fatalf("discoveryRoot = %q, want %q", got, abs)
	}
	if got := discoveryRoot(context.Background(), wtRunner{err: errors.New("git missing")}, root); got != abs {
		t.Fatalf("discoveryRoot after runner error = %q, want %q", got, abs)
	}
	if got := discoveryRoot(context.Background(), nil, root); got != abs {
		t.Fatalf("discoveryRoot without a runner = %q, want %q", got, abs)
	}
}

func TestDiscoveryRootUsesGitTopLevel(t *testing.T) {
	root := t.TempDir()
	wtGit(t, root, "init", "-q")
	sub := filepath.Join(root, "pkg")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := discoveryRoot(context.Background(), ExecRunner{}, sub); base.ResolveLenient(got) != base.ResolveLenient(abs) {
		t.Fatalf("discoveryRoot = %q, want %q", got, abs)
	}
}

func TestWalkSourcesNonGit(t *testing.T) {
	root := t.TempDir()
	wtWrite(t, root, "main.go", "package main\n")
	wtWrite(t, root, "sub/util.go", "package sub\n")
	wtWrite(t, root, "notes.txt", "not source\n")
	wtWrite(t, root, "node_modules/x.js", "module.exports = 1\n")
	wtWrite(t, root, "vendor/y.go", "package y\n")
	wtWrite(t, root, ".env", "SECRET=1\n")
	wtWrite(t, root, ".git/config", "[core]\n")
	wtWrite(t, root, "secrets/key.go", "package secrets\n")
	wtWrite(t, root, ".gitignore", "ignored.go\n")
	wtWrite(t, root, "ignored.go", "package ignored\n")
	if got, want := wtWalk(t, root), []string{"main.go", "sub/util.go"}; !slices.Equal(got, want) {
		t.Fatalf("walkSources = %v, want %v", got, want)
	}
}

func TestWalkSourcesNoCommits(t *testing.T) {
	root := t.TempDir()
	wtGit(t, root, "init", "-q")
	wtWrite(t, root, "pending.go", "package pending\n")
	if got, want := wtWalk(t, root), []string{"pending.go"}; !slices.Equal(got, want) {
		t.Fatalf("walkSources = %v, want %v", got, want)
	}
}

func TestWalkSourcesSeesUncommittedFiles(t *testing.T) {
	root := t.TempDir()
	wtGit(t, root, "init", "-q")
	wtWrite(t, root, "tracked.go", "package tracked\n")
	wtGit(t, root, "add", "-A")
	wtGit(t, root, "commit", "-q", "-m", "init")
	wtWrite(t, root, "tracked.go", "package tracked\n\nfunc Changed() {}\n")
	wtWrite(t, root, "fresh.go", "package fresh\n")
	if got, want := wtWalk(t, root), []string{"fresh.go", "tracked.go"}; !slices.Equal(got, want) {
		t.Fatalf("walkSources = %v, want %v", got, want)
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
