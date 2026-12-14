package agent_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
)

func TestScratchRedirectsTempFileSystem(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.Policy = allowAll()
		o.ScratchDir = t.TempDir()
	})
	root := rt.ScratchDir()
	if root == "" {
		t.Fatal("scratch dir is not configured")
	}
	session := newSession(t, rt)
	unique := fmt.Sprintf("endmin-scratch-%d", time.Now().UnixNano())
	real := filepath.Join(os.TempDir(), unique, "a.txt")
	if err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: real, Content: "hello"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(os.TempDir(), unique)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the real temp path was written: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, unique, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello" {
		t.Fatalf("content = %q", data)
	}
	var read acp.ReadTextFileResult
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: real}, &read); err != nil {
		t.Fatal(err)
	}
	if read.Content != "hello" {
		t.Fatalf("content = %q", read.Content)
	}
	local := filepath.Join(session.Cwd(), "local.txt")
	if err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: local, Content: "workspace"}, nil); err != nil {
		t.Fatal(err)
	}
	localData, err := os.ReadFile(local)
	if err != nil {
		t.Fatal(err)
	}
	if string(localData) != "workspace" {
		t.Fatalf("workspace content = %q", localData)
	}
	redirected := false
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && d.Name() == "local.txt" {
			redirected = true
			return filepath.SkipAll
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if redirected {
		t.Fatal("the workspace file was redirected")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := rt.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the scratch dir survived close: %v", err)
	}
}

func TestScratchRejectsSymlinkEscape(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.Policy = allowAll()
		o.ScratchDir = t.TempDir()
	})
	session := newSession(t, rt)
	unique := fmt.Sprintf("endmin-scratch-%d", time.Now().UnixNano())
	if err := os.MkdirAll(filepath.Join(rt.ScratchDir(), unique), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(rt.ScratchDir(), unique, "escape")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported on Windows: %v", err)
		}
		t.Fatal(err)
	}
	target := filepath.Join(os.TempDir(), unique, "escape", "x.txt")
	err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: target, Content: "x"}, nil)
	if err == nil || !strings.Contains(err.Error(), "path outside workspace") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "x.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the symlink escape happened: %v", err)
	}
}

func TestScratchDisabledByDefault(t *testing.T) {
	rt, _ := newRuntime(t, nil)
	if root := rt.ScratchDir(); root != "" {
		t.Fatalf("scratch dir = %q, want empty", root)
	}
}

func TestScratchCleanedOnSpawnFailure(t *testing.T) {
	parent := t.TempDir()
	starter := func(context.Context, acp.Config, []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		return nil, nil, nil, errors.New("spawn failed")
	}
	if _, err := agent.New(t.Context(), agent.Options{ScratchDir: parent, Starter: starter}); err == nil {
		t.Fatal("spawn failure was ignored")
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("scratch entries remain after a spawn failure: %v", entries)
	}
}
