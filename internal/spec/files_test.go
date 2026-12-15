package spec

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type memFiles struct {
	mu    sync.Mutex
	files map[string][]byte
	modes map[string]fs.FileMode
}

func newMemFiles() *memFiles {
	return &memFiles{files: map[string][]byte{}, modes: map[string]fs.FileMode{}}
}

func (m *memFiles) ReadFile(path string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.files[path]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	}
	return bytes.Clone(data), nil
}

func (m *memFiles) WriteFile(path string, data []byte, perm fs.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[path] = bytes.Clone(data)
	m.modes[path] = perm
	return nil
}

func (m *memFiles) Stat(path string) (fs.FileInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.files[path]
	if !ok {
		return nil, &fs.PathError{Op: "stat", Path: path, Err: fs.ErrNotExist}
	}
	return memInfo{name: filepath.Base(path), size: int64(len(data)), mode: m.modes[path]}, nil
}

func (m *memFiles) content(path string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.files[path]
	return string(data), ok
}

type memInfo struct {
	name string
	size int64
	mode fs.FileMode
}

func (i memInfo) Name() string       { return i.name }
func (i memInfo) Size() int64        { return i.size }
func (i memInfo) Mode() fs.FileMode  { return i.mode }
func (i memInfo) ModTime() time.Time { return time.Time{} }
func (i memInfo) IsDir() bool        { return false }
func (i memInfo) Sys() any           { return nil }

func TestAcceptAndLoadThroughInjectedFiles(t *testing.T) {
	files := newMemFiles()
	run := &StageRun{Dir: t.TempDir(), Graph: MainStageGraph(), Files: files}
	schema := mustSchema(t, StageResearch)
	markdown := validMarkdown(schema)
	violations, path, err := run.Accept(StageOutput{Stage: StageResearch, Outcome: OutcomeAdvance, Markdown: markdown})
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 0 {
		t.Fatalf("violations = %+v", violations)
	}
	wantPath := filepath.Join(run.Dir, "01_research", "output", "research.md")
	if path != wantPath {
		t.Fatalf("path = %q, want %q", path, wantPath)
	}
	body, ok := files.content(wantPath)
	if !ok {
		t.Fatal("accepted output was not written through the injected files")
	}
	if body != strings.TrimSpace(markdown)+"\n" {
		t.Fatalf("body = %q", body)
	}
	outcome, ok := files.content(wantPath + outcomeFileSuffix)
	if !ok || outcome != string(OutcomeAdvance)+"\n" {
		t.Fatalf("outcome sidecar = %q, %v", outcome, ok)
	}
	loaded, err := run.Load(StageResearch)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Stage != StageResearch || loaded.Outcome != OutcomeAdvance {
		t.Fatalf("loaded = %+v", loaded)
	}
	if loaded.Markdown != body {
		t.Fatalf("markdown = %q, want %q", loaded.Markdown, body)
	}
	if _, err := os.Stat(filepath.Join(run.Dir, "01_research")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("injected writes reached the operating system: %v", err)
	}
}

func TestInjectedFilesMissingOutput(t *testing.T) {
	files := newMemFiles()
	run := &StageRun{Dir: t.TempDir(), Graph: MainStageGraph(), Files: files}
	if _, err := run.Load(StageResearch); !errors.Is(err, ErrMissingOutput) {
		t.Fatalf("error = %v, want %v", err, ErrMissingOutput)
	}
	path, err := run.OutputPath(StageResearch)
	if err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(path, []byte("## Evidence\n\nProse.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Load(StageResearch); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("no sidecar: error = %v, want %v", err, ErrInvalidOutput)
	}
	if err := files.WriteFile(path+outcomeFileSuffix, []byte("advance\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Load(StageResearch); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("missing headings: error = %v, want %v", err, ErrInvalidOutput)
	}
}
