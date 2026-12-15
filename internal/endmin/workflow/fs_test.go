package workflow_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

func openStore(t *testing.T) *base.DB {
	t.Helper()
	db, err := base.OpenDB(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	return db
}

func newFS(t *testing.T, db *base.DB, prefix string, overlay fs.FS, synth workflow.VFSSynth) *workflow.VFS {
	t.Helper()
	fsys, err := workflow.NewVFS(db, prefix, overlay, synth)
	if err != nil {
		t.Fatalf("new vfs: %v", err)
	}
	return fsys
}

func mustWrite(t *testing.T, fsys *workflow.VFS, name, data string) {
	t.Helper()
	if err := fsys.WriteFile(name, []byte(data), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func testAssets() fs.FS {
	return fstest.MapFS{
		"workflows/endmin/CONTEXT.md":                    &fstest.MapFile{Data: []byte("workflow contract\n"), Mode: 0o644},
		"workflows/endmin/stages/01_research/CONTEXT.md": &fstest.MapFile{Data: []byte("research contract\n"), Mode: 0o644},
		"workflows/endmin/stages/02_design/CONTEXT.md":   &fstest.MapFile{Data: []byte("design contract\n"), Mode: 0o644},
		"workflows/endmin/workers/discover.md":           &fstest.MapFile{Data: []byte("worker brief\n"), Mode: 0o644},
	}
}

func TestFSTestConformance(t *testing.T) {
	dir := t.TempDir()
	fsys := newFS(t, openStore(t), filepath.Join(dir, "workflows", "workflow"), testAssets(), nil)
	mustWrite(t, fsys, "runs/run-a/cwd.txt", "/repo\n")
	mustWrite(t, fsys, "runs/run-a/task.md", "# Task\n\nDo the thing.\n")
	mustWrite(t, fsys, "runs/run-a/01_research/output/research.md", "# Findings\n\n## Evidence\n\nprose\n")
	mustWrite(t, fsys, "runs/run-a/01_research/output/research.md.outcome", "advance\n")
	err := fstest.TestFS(fsys,
		"runs/run-a/cwd.txt",
		"runs/run-a/task.md",
		"runs/run-a/01_research/output/research.md",
		"runs/run-a/01_research/output/research.md.outcome",
		"stages/01_research/CONTEXT.md",
		"stages/02_design/CONTEXT.md",
	)
	if err != nil {
		t.Fatal(err)
	}
}

func TestStoredReturnsPersistedEntriesOnly(t *testing.T) {
	dir := t.TempDir()
	fsys := newFS(t, openStore(t), filepath.Join(dir, "workflows", "workflow"), testAssets(), nil)
	mustWrite(t, fsys, "runs/run-a/cwd.txt", "/repo\n")
	entries, err := fsys.Stored("runs")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("stored runs = %+v, want one entry", entries)
	}
	entry := entries[0]
	if entry.Path != "runs/run-a/cwd.txt" || string(entry.Data) != "/repo\n" || entry.MTime.IsZero() {
		t.Fatalf("stored entry = %+v", entry)
	}
	if perm := entry.Mode.Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("stored entry mode = %o, want 0600", perm)
	}
	overlay, err := fsys.Stored("stages")
	if err != nil {
		t.Fatal(err)
	}
	if len(overlay) != 0 {
		t.Fatalf("stored stages = %+v, want the read-only overlay excluded", overlay)
	}
}

func TestContainsAndRel(t *testing.T) {
	dir := t.TempDir()
	prefix := filepath.Join(dir, "workflows", "workflow")
	fsys := newFS(t, openStore(t), prefix, nil, nil)
	tests := []struct {
		name string
		path string
		rel  string
		ok   bool
	}{
		{name: "root", path: prefix, rel: "", ok: true},
		{name: "root slash", path: prefix + "/", rel: "", ok: true},
		{name: "file", path: prefix + "/runs/run-a/cwd.txt", rel: "runs/run-a/cwd.txt", ok: true},
		{name: "clean", path: prefix + "/runs/run-a/../run-b/cwd.txt", rel: "runs/run-b/cwd.txt", ok: true},
		{name: "escape", path: prefix + "/../workflow2", ok: false},
		{name: "sibling", path: filepath.Join(dir, "workflows", "workflow2"), ok: false},
		{name: "outside", path: filepath.Join(dir, "other"), ok: false},
		{name: "root of filesystem", path: string(filepath.Separator), ok: false},
		{name: "relative", path: "runs/run-a/cwd.txt", ok: false},
		{name: "empty", path: "", ok: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rel, ok := fsys.Rel(tc.path)
			if ok != tc.ok || rel != tc.rel {
				t.Fatalf("Rel(%q) = %q, %v, want %q, %v", tc.path, rel, ok, tc.rel, tc.ok)
			}
			if got := fsys.Contains(tc.path); got != tc.ok {
				t.Fatalf("Contains(%q) = %v, want %v", tc.path, got, tc.ok)
			}
		})
	}
}

func TestSymlinkedAgentDirIsCanonicalised(t *testing.T) {
	real := t.TempDir()
	parent := t.TempDir()
	link := filepath.Join(parent, "agent")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	linked := filepath.Join(link, "workflows", "workflow")
	resolved := filepath.Join(real, "workflows", "workflow")
	fsys := newFS(t, openStore(t), linked, nil, nil)
	for _, path := range []string{
		filepath.Join(linked, "runs", "run-a", "cwd.txt"),
		filepath.Join(resolved, "runs", "run-a", "cwd.txt"),
	} {
		if !fsys.Contains(path) {
			t.Fatalf("Contains(%q) = false", path)
		}
	}
	mustWrite(t, fsys, filepath.Join(linked, "runs", "run-a", "cwd.txt"), "/repo\n")
	data, err := fsys.ReadFile(filepath.Join(resolved, "runs", "run-a", "cwd.txt"))
	if err != nil {
		t.Fatalf("read through the resolved root: %v", err)
	}
	if string(data) != "/repo\n" {
		t.Fatalf("data = %q", data)
	}
}

func TestWriteReadAndStat(t *testing.T) {
	dir := t.TempDir()
	fsys := newFS(t, openStore(t), filepath.Join(dir, "workflows", "workflow"), nil, nil)
	if err := fsys.WriteFile("runs/run-a/cwd.txt", []byte("/repo\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	info, err := fsys.Stat("runs/run-a/cwd.txt")
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 6 || info.Mode().Perm() != 0o640 || info.IsDir() {
		t.Fatalf("stat = %+v", info)
	}
	if info.ModTime().IsZero() {
		t.Fatal("mod time is zero")
	}
	data, err := fsys.ReadFile("runs/run-a/cwd.txt")
	if err != nil || string(data) != "/repo\n" {
		t.Fatalf("read = %q, %v", data, err)
	}
	dirInfo, err := fsys.Stat("runs/run-a")
	if err != nil || !dirInfo.IsDir() {
		t.Fatalf("dir stat = %+v, %v", dirInfo, err)
	}
	if _, err := fsys.Stat("runs/run-b"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing stat error = %v, want %v", err, fs.ErrNotExist)
	}
	if _, err := fsys.ReadFile("runs/run-a/missing.md"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing read error = %v, want %v", err, fs.ErrNotExist)
	}
	if _, err := fsys.ReadFile("../escape.md"); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("escaping read error = %v, want %v", err, fs.ErrInvalid)
	}
	if err := fsys.WriteFile("runs/../escape.md", []byte("x"), 0o600); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("escaping write error = %v, want %v", err, fs.ErrInvalid)
	}
	names, err := fsys.ReadDir("runs")
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0].Name() != "run-a" || !names[0].IsDir() {
		t.Fatalf("runs entries = %+v", names)
	}
	if err := fsys.MkdirAll("runs/run-b/01_research/output", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := fsys.Stat("runs/run-b"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("mkdir created an entry: %v", err)
	}
}

func TestReadFileAcceptsAbsoluteVirtualPaths(t *testing.T) {
	dir := t.TempDir()
	prefix := filepath.Join(dir, "workflows", "workflow")
	fsys := newFS(t, openStore(t), prefix, nil, nil)
	mustWrite(t, fsys, "runs/run-a/task.md", "task\n")
	data, err := fsys.ReadFile(filepath.Join(prefix, "runs", "run-a", "task.md"))
	if err != nil || string(data) != "task\n" {
		t.Fatalf("read = %q, %v", data, err)
	}
	if _, err := fsys.ReadFile(filepath.Join(dir, "other.md")); !errors.Is(err, workflow.ErrVFSOutside) {
		t.Fatalf("outside read error = %v, want %v", err, workflow.ErrVFSOutside)
	}
}

func TestCreateExclusive(t *testing.T) {
	dir := t.TempDir()
	fsys := newFS(t, openStore(t), filepath.Join(dir, "workflows", "workflow"), nil, nil)
	if err := fsys.CreateExclusive("runs/run-a/.run", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fsys.CreateExclusive("runs/run-a/.run", []byte("x"), 0o600); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second create error = %v, want %v", err, fs.ErrExist)
	}
	data, err := fsys.ReadFile("runs/run-a/.run")
	if err != nil || string(data) != "x" {
		t.Fatalf("read = %q, %v", data, err)
	}
}

func TestCreateExclusiveUnderConcurrency(t *testing.T) {
	dir := t.TempDir()
	fsys := newFS(t, openStore(t), filepath.Join(dir, "workflows", "workflow"), nil, nil)
	var wg sync.WaitGroup
	var mu sync.Mutex
	created := 0
	for range 20 {
		wg.Go(func() {
			err := fsys.CreateExclusive("runs/run-a/.run", []byte("x"), 0o600)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				created++
			case !errors.Is(err, fs.ErrExist):
				t.Errorf("create error = %v, want %v", err, fs.ErrExist)
			}
		})
	}
	wg.Wait()
	if created != 1 {
		t.Fatalf("created = %d, want 1", created)
	}
}

func TestAppendAndRemove(t *testing.T) {
	dir := t.TempDir()
	fsys := newFS(t, openStore(t), filepath.Join(dir, "workflows", "workflow"), nil, nil)
	if err := fsys.AppendFile("runs/run-a/notes.md", []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fsys.AppendFile("runs/run-a/notes.md", []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	data, err := fsys.ReadFile("runs/run-a/notes.md")
	if err != nil || string(data) != "one\ntwo\n" {
		t.Fatalf("appended = %q, %v", data, err)
	}
	info, err := fsys.Stat("runs/run-a/notes.md")
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("append changed the mode: %+v, %v", info, err)
	}
	if err := fsys.Remove("runs/run-a/notes.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := fsys.Stat("runs/run-a/notes.md"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat after remove = %v, want %v", err, fs.ErrNotExist)
	}
	if err := fsys.Remove("runs/run-a/notes.md"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("remove missing error = %v, want %v", err, fs.ErrNotExist)
	}
	mustWrite(t, fsys, "runs/run-a/01_research/output/research.md", "body\n")
	if err := fsys.Remove("runs/run-a/01_research"); err != nil {
		t.Fatal(err)
	}
	if _, err := fsys.Stat("runs/run-a/01_research/output/research.md"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("nested file survived: %v", err)
	}
}

func TestContractsOverlayIsReadOnly(t *testing.T) {
	dir := t.TempDir()
	fsys := newFS(t, openStore(t), filepath.Join(dir, "workflows", "workflow"), testAssets(), nil)
	data, err := fsys.ReadFile("stages/01_research/CONTEXT.md")
	if err != nil || string(data) != "research contract\n" {
		t.Fatalf("contract = %q, %v", data, err)
	}
	info, err := fsys.Stat("stages/01_research/CONTEXT.md")
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len("research contract\n")) {
		t.Fatalf("contract stat = %+v, %v", info, err)
	}
	entries, err := fsys.ReadDir("stages")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if strings.Join(names, ",") != "01_research,02_design" {
		t.Fatalf("stage folders = %v", names)
	}
	root, err := fsys.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range root {
		if entry.Name() == "stages" && entry.IsDir() {
			found = true
		}
		if entry.Name() == "CONTEXT.md" || entry.Name() == "workers" {
			t.Fatalf("root overlay leaked %q", entry.Name())
		}
	}
	if !found {
		t.Fatal("root listing is missing the stages directory")
	}
	for _, op := range []struct {
		name string
		call func() error
	}{
		{name: "write", call: func() error { return fsys.WriteFile("stages/01_research/CONTEXT.md", []byte("x"), 0o600) }},
		{name: "append", call: func() error { return fsys.AppendFile("stages/01_research/CONTEXT.md", []byte("x"), 0o600) }},
		{name: "create", call: func() error { return fsys.CreateExclusive("stages/01_research/CONTEXT.md", []byte("x"), 0o600) }},
		{name: "remove", call: func() error { return fsys.Remove("stages/01_research/CONTEXT.md") }},
		{name: "remove folder", call: func() error { return fsys.Remove("stages/01_research") }},
	} {
		t.Run(op.name, func(t *testing.T) {
			if err := op.call(); !errors.Is(err, workflow.ErrVFSReadOnly) {
				t.Fatalf("error = %v, want %v", err, workflow.ErrVFSReadOnly)
			}
		})
	}
	if again, err := fsys.ReadFile("stages/01_research/CONTEXT.md"); err != nil || !bytes.Equal(again, data) {
		t.Fatalf("contract changed: %q, %v", again, err)
	}
}

func TestEmbeddedAssetsServeTheContracts(t *testing.T) {
	dir := t.TempDir()
	fsys := newFS(t, openStore(t), filepath.Join(dir, "workflows", "workflow"), workflow.AssetFiles(), nil)
	want, err := fs.ReadFile(workflow.AssetFiles(), "workflows/endmin/stages/02_design/CONTEXT.md")
	if err != nil {
		t.Fatal(err)
	}
	got, err := fsys.ReadFile("stages/02_design/CONTEXT.md")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("embedded contract differs from the served overlay")
	}
}

func TestSynthOverlay(t *testing.T) {
	dir := t.TempDir()
	synth := synthFS{fsys: fstest.MapFS{
		"runs/run-a/knowledge/index.md":      &fstest.MapFile{Data: []byte("# Knowledge\n"), Mode: 0o644},
		"runs/run-a/knowledge/entities/a.md": &fstest.MapFile{Data: []byte("entity a\n"), Mode: 0o644},
	}}
	fsys := newFS(t, openStore(t), filepath.Join(dir, "workflows", "workflow"), nil, synth)
	mustWrite(t, fsys, "runs/run-a/cwd.txt", "/repo\n")
	data, err := fsys.ReadFile("runs/run-a/knowledge/index.md")
	if err != nil || string(data) != "# Knowledge\n" {
		t.Fatalf("read = %q, %v", data, err)
	}
	entries, err := fsys.ReadDir("runs/run-a")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if strings.Join(names, ",") != "cwd.txt,knowledge" {
		t.Fatalf("entries = %v", names)
	}
	if _, err := fsys.Stat("runs/run-a/knowledge"); err != nil {
		t.Fatalf("synthetic dir stat: %v", err)
	}
	if err := fsys.WriteFile("runs/run-a/knowledge/index.md", []byte("x"), 0o600); !errors.Is(err, workflow.ErrVFSReadOnly) {
		t.Fatalf("write error = %v, want %v", err, workflow.ErrVFSReadOnly)
	}
}

func TestGlob(t *testing.T) {
	dir := t.TempDir()
	fsys := newFS(t, openStore(t), filepath.Join(dir, "workflows", "workflow"), testAssets(), nil)
	mustWrite(t, fsys, "runs/run-a/cwd.txt", "/repo\n")
	mustWrite(t, fsys, "runs/run-b/cwd.txt", "/other\n")
	mustWrite(t, fsys, "runs/run-b/task.md", "task\n")
	got, err := fsys.Glob("runs/*/cwd.txt")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "runs/run-a/cwd.txt,runs/run-b/cwd.txt" {
		t.Fatalf("glob = %v", got)
	}
}

func TestConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	fsys := newFS(t, openStore(t), filepath.Join(dir, "workflows", "workflow"), nil, nil)
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			name := filepath.Join("runs", "run-a", "notes", string(rune('a'+i))+".md")
			if err := fsys.WriteFile(name, []byte(name), 0o600); err != nil {
				t.Errorf("write %s: %v", name, err)
				return
			}
		})
	}
	wg.Wait()
	for i := range 32 {
		name := filepath.Join("runs", "run-a", "notes", string(rune('a'+i))+".md")
		data, err := fsys.ReadFile(name)
		if err != nil || string(data) != name {
			t.Fatalf("read %s = %q, %v", name, data, err)
		}
	}
	for range 20 {
		wg.Go(func() {
			for range 10 {
				if err := fsys.AppendFile("runs/run-a/notes.md", []byte("x"), 0o600); err != nil {
					t.Errorf("append: %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
	data, err := fsys.ReadFile("runs/run-a/notes.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 200 {
		t.Fatalf("appended length = %d, want 200", len(data))
	}
}

type synthFS struct {
	fsys fstest.MapFS
}

func (s synthFS) Synthesize(rel string) ([]byte, bool) {
	data, err := fs.ReadFile(s.fsys, rel)
	if err != nil {
		return nil, false
	}
	return data, true
}

func (s synthFS) List(dir string) []fs.DirEntry {
	if dir == "" {
		dir = "."
	}
	entries, err := fs.ReadDir(s.fsys, dir)
	if err != nil {
		return nil
	}
	return entries
}

func initRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	testkit.Git(t, root, "init", "-q")
	testkit.Git(t, root, "config", "core.autocrlf", "false")
	write(t, filepath.Join(root, "a.txt"), "alpha\n")
	write(t, filepath.Join(root, "pkg", "b.txt"), "beta\n")
	testkit.Git(t, root, "add", "-A")
	testkit.Git(t, root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "init")
	return root
}

func listing(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == ".git" {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		out = append(out, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func TestWorktreeBaseline(t *testing.T) {
	testkit.RequireGit(t)
	root := initRepo(t)
	agentDir := t.TempDir()
	before := listing(t, root)
	status := testkit.Git(t, root, "status", "--porcelain")
	var seen string
	err := workflow.WithBaseline(context.Background(), root, agentDir, nil, func(dir string) error {
		seen = dir
		if dir == root {
			t.Fatal("the baseline must not reuse the working tree")
		}
		data, err := os.ReadFile(filepath.Join(dir, "a.txt"))
		if err != nil {
			return err
		}
		if string(data) != "alpha\n" {
			t.Fatalf("worktree a.txt = %q", data)
		}
		return os.WriteFile(filepath.Join(dir, "a.txt"), []byte("changed\n"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen == "" {
		t.Fatal("the callback never ran")
	}
	if _, err := os.Stat(seen); !os.IsNotExist(err) {
		t.Fatalf("the worktree must be removed: %v", err)
	}
	if got := testkit.Git(t, root, "status", "--porcelain"); got != status {
		t.Fatalf("working tree status changed: %q, want %q", got, status)
	}
	if got := listing(t, root); !slices.Equal(got, before) {
		t.Fatalf("working tree listing changed: %v, want %v", got, before)
	}
	if entries, err := os.ReadDir(filepath.Join(agentDir, "workflow-worktrees")); err != nil || len(entries) != 0 {
		t.Fatalf("worktree leftovers: %v %v", entries, err)
	}
}

func TestWorktreeBaselineNeedsGit(t *testing.T) {
	testkit.RequireGit(t)
	root := t.TempDir()
	err := workflow.WithBaseline(context.Background(), root, t.TempDir(), nil, func(string) error {
		t.Fatal("the callback must not run without a repository")
		return nil
	})
	if err == nil {
		t.Fatal("a non-git directory must be refused")
	}
}

func TestImpactedNarrowsGoTests(t *testing.T) {
	t.Parallel()
	root := filepath.Join("testdata", "fixmod")
	graph, err := workflow.BuildCodeGraph(context.Background(), root, workflow.CodeGraphOptions{})
	if err != nil {
		t.Fatal(err)
	}
	run, err := graph.Definition("fixmod/a.Run")
	if err != nil {
		t.Fatal(err)
	}
	diff := fmt.Sprintf("+++ b/a/a.go\n@@ -%d,1 +%d,1 @@\n-old\n+new\n", run.Line, run.Line)
	list := []workflow.Check{{Name: "go-test", Kind: workflow.CheckTest, Argv: []string{"go", "test", "-json", "-count=1", "./..."}}}
	narrowed := workflow.ImpactedChecks(graph, diff, list)
	if len(narrowed) != 1 {
		t.Fatalf("checks = %+v", narrowed)
	}
	argv := strings.Join(narrowed[0].Argv, " ")
	if !strings.Contains(argv, "-run ^(TestRun)$") || !strings.Contains(argv, "./a") {
		t.Fatalf("argv = %q", argv)
	}
	if unchanged := workflow.ImpactedChecks(graph, "", list); !slices.Equal(unchanged[0].Argv, list[0].Argv) {
		t.Fatalf("empty diff narrowed the checks: %v", unchanged[0].Argv)
	}
}
