package agent_test

import (
	"context"
	"errors"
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

func allowAll() agent.PermissionPolicy {
	return agent.PolicyFunc(func(_ context.Context, _ agent.PermissionRequest) (agent.Decision, error) {
		return agent.Decision{Verdict: agent.VerdictAllow}, nil
	})
}

func TestFileSystemReadAndWrite(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) { o.Policy = allowAll() })
	session := newSession(t, rt)
	source := filepath.Join(session.Cwd(), "notes.txt")
	if err := os.WriteFile(source, []byte("a\nb\nc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var read acp.ReadTextFileResult
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: "notes.txt"}, &read); err != nil {
		t.Fatal(err)
	}
	if read.Content != "a\nb\nc\n" {
		t.Fatalf("content = %q", read.Content)
	}
	line, limit := 2, 1
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: "notes.txt", Line: &line, Limit: &limit}, &read); err != nil {
		t.Fatal(err)
	}
	if read.Content != "b" {
		t.Fatalf("content = %q", read.Content)
	}
	if err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: "sub/new.txt", Content: "hi"}, nil); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(filepath.Join(session.Cwd(), "sub", "new.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(written) != "hi" {
		t.Fatalf("written = %q", written)
	}
}

func TestFileSystemDeniesPathEscape(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) { o.Policy = allowAll() })
	session := newSession(t, rt)
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	var read acp.ReadTextFileResult
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: secret}, &read); err == nil {
		t.Fatal("absolute escape allowed")
	}
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: "../secret.txt"}, &read); err == nil {
		t.Fatal("relative escape allowed")
	}
	if err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: filepath.Join(outside, "x.txt"), Content: "x"}, nil); err == nil {
		t.Fatal("write escape allowed")
	}
	if _, err := os.Stat(filepath.Join(outside, "x.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("escaped write happened: %v", err)
	}
	link := filepath.Join(session.Cwd(), "escape")
	if err := os.Symlink(outside, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported on Windows: %v", err)
		}
		t.Fatal(err)
	}
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: "escape/secret.txt"}, &read); err == nil {
		t.Fatal("symlink escape allowed")
	}
	if err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: "escape/new.txt", Content: "x"}, nil); err == nil {
		t.Fatal("symlink write escape allowed")
	}
}

func TestFileSystemAllowsAddDirs(t *testing.T) {
	shared := t.TempDir()
	file := filepath.Join(shared, "shared.txt")
	if err := os.WriteFile(file, []byte("shared"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt, fake := newRuntime(t, func(o *agent.Options) { o.Policy = allowAll() })
	session, err := rt.NewSession(context.Background(), agent.SessionOptions{Cwd: t.TempDir(), AddDirs: []string{shared}})
	if err != nil {
		t.Fatal(err)
	}
	var read acp.ReadTextFileResult
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: file}, &read); err != nil {
		t.Fatal(err)
	}
	if read.Content != "shared" {
		t.Fatalf("content = %q", read.Content)
	}
}

func TestWriteRequiresPermission(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.PermissionTimeout = 50 * time.Millisecond
	})
	session := newSession(t, rt)
	err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: "denied.txt", Content: "x"}, nil)
	if err == nil {
		t.Fatal("write without permission allowed")
	}
	if !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(session.Cwd(), "denied.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("denied write happened: %v", err)
	}
}
