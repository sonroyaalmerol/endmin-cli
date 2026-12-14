package agent

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
)

type fakeVirtual struct {
	files map[string][]byte
}

func (f fakeVirtual) Contains(path string) bool {
	_, ok := f.files[path]
	return ok
}

func (f fakeVirtual) ReadFile(path string) ([]byte, error) {
	data, ok := f.files[path]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return data, nil
}

func TestVirtualFSReadAndWrite(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, "work")
	agentDir := filepath.Join(root, "agent")
	runtime := &Runtime{sessions: map[string]*Session{}}
	session := &Session{rt: runtime, id: "s1", cwd: workDir}
	runtime.sessions["s1"] = session
	path := filepath.Join(agentDir, "workflows", "endmin", "runs", "run-abc123", "task.md")
	runtime.SetVirtualFS(fakeVirtual{files: map[string][]byte{path: []byte("one\ntwo\nthree\n")}})

	full, err := runtime.readTextFile(context.Background(), acp.ReadTextFileParams{SessionID: "s1", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if full.Content != "one\ntwo\nthree\n" {
		t.Fatalf("content = %q", full.Content)
	}
	line, limit := 2, 1
	window, err := runtime.readTextFile(context.Background(), acp.ReadTextFileParams{SessionID: "s1", Path: path, Line: &line, Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	if window.Content != "two" {
		t.Fatalf("window = %q, want %q", window.Content, "two")
	}

	err = runtime.writeTextFile(context.Background(), acp.WriteTextFileParams{SessionID: "s1", Path: path, Content: "changed"})
	if err == nil || !errors.Is(err, ErrVirtualWrite) || !strings.Contains(err.Error(), "workflow_read") {
		t.Fatalf("virtual write = %v, want ErrVirtualWrite naming workflow_read", err)
	}
	if _, err := runtime.readTextFile(context.Background(), acp.ReadTextFileParams{SessionID: "s1", Path: filepath.Join(agentDir, "workflows", "endmin", "missing.md")}); err == nil {
		t.Fatal("a missing virtual file must not fall through to the disk read")
	}
}
