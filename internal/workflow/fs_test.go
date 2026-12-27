package workflow_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

func openStore(t *testing.T) *storage.Engine {
	t.Helper()
	engine, err := storage.OpenEngine(t.Context(), t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := engine.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	return engine
}

func newFS(t *testing.T, engine *storage.Engine, prefix string, overlay fs.FS, synth workflow.VFSSynth) *workflow.VFS {
	t.Helper()
	fsys, err := workflow.NewVFS(engine, prefix, overlay, synth)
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
		"stages/01_research/CONTEXT.md": &fstest.MapFile{Data: []byte("research contract\n"), Mode: 0o644},
		"stages/02_design/CONTEXT.md":   &fstest.MapFile{Data: []byte("design contract\n"), Mode: 0o644},
		"workers/discover.md":           &fstest.MapFile{Data: []byte("worker brief\n"), Mode: 0o644},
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

func TestAMissingFileSatisfiesOSIsNotExist(t *testing.T) {
	fsys := newFS(t, openStore(t), filepath.Join(t.TempDir(), "workflows", "workflow"), nil, nil)
	if _, err := fsys.ReadFile("runs/run-a/state.json"); !os.IsNotExist(err) {
		t.Fatalf("read = %v; want an error os.IsNotExist accepts, as callers of a disk file expect", err)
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

func namesUnderFiles(t *testing.T, dir string, files ...string) []string {
	t.Helper()
	fsys := newFS(t, openStore(t), t.TempDir(), nil, nil)
	for _, name := range files {
		mustWrite(t, fsys, name, "x")
	}
	names, err := workflow.NamesUnder(fsys, dir)
	if err != nil {
		t.Fatalf("names under %q: %v", dir, err)
	}
	return names
}

func TestNamesUnderTheRootAreTheTopLevelNames(t *testing.T) {
	got := namesUnderFiles(t, "", "runs/run-1/a", "runs/run-2/a", "notes.md", "\u00e9/x")
	want := []string{"notes.md", "runs", "\u00e9"}
	if !slices.Equal(got, want) {
		t.Fatalf("names = %q, want %q: each top level name once", got, want)
	}
}

func TestNamesUnderADirectoryAreItsChildrenOnceEachInByteOrder(t *testing.T) {
	got := namesUnderFiles(t, "runs",
		"runs/run-10", "runs/run-1/b", "runs/run-1/a", "runs/run-1.txt", "runs/run-1-extra", "runs/run-1",
		"runs/run-0/deep/er/file", "runs-old/x", "runs.md", "runs0", "run")
	want := []string{"run-0", "run-1", "run-1-extra", "run-1.txt", "run-10"}
	if !slices.Equal(got, want) {
		t.Fatalf("names = %q, want %q: a file, its subtree and its ASCII neighbors, and no sibling of the directory", got, want)
	}
}

func TestNamesUnderAMissingDirectoryAreNone(t *testing.T) {
	if got := namesUnderFiles(t, "absent", "runs/run-1/a"); len(got) != 0 {
		t.Fatalf("names = %q, want none for a directory with no files", got)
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
