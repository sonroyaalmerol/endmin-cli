package sandbox_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
)

func TestMain(m *testing.M) { sandbox.Main(); os.Exit(m.Run()) }

func TestSandboxBoundaries(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		t.Skip("unsupported OS")
	}
	parent := t.TempDir()
	root := filepath.Join(parent, "project with spaces")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"read-only", "workspace-write"} {
		t.Run(mode, func(t *testing.T) {
			ctx, err := sandbox.WithMode(t.Context(), root, mode)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := sandbox.CommandArgs(ctx, parent, []string{"test"}); err == nil {
				t.Fatal("accepted working directory outside project")
			}
			run := func(script, ps string) process.RunResult {
				args := []string{"/bin/sh", "-c", script}
				if runtime.GOOS == "windows" {
					args = []string{"powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "$ErrorActionPreference='Stop'; " + ps}
				}
				r, err := process.RunCommand(ctx, root, args, nil, 30*time.Second, 8192)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			if r := run("echo ready", "Write-Output ready"); r.Code != 0 || strings.TrimSpace(r.Stdout) != "ready" {
				t.Fatalf("sandbox launch: %+v", r)
			}
			if r := run("echo value > local", "Set-Content local value"); (r.Code == 0) != (mode == "workspace-write") {
				t.Fatalf("local write: %+v", r)
			}
			if mode == "workspace-write" {
				data, err := os.ReadFile(filepath.Join(root, "local"))
				if err != nil || strings.TrimSpace(string(data)) != "value" {
					t.Fatalf("workspace file %q: %v", data, err)
				}
			}
			if r := run("sh -c 'echo value > ../outside'", "[IO.File]::WriteAllText([IO.Path]::GetFullPath('..\\outside'), 'value')"); r.Code == 0 {
				t.Fatalf("outside write: %+v", r)
			}
			if _, err := os.Stat(filepath.Join(parent, "outside")); !os.IsNotExist(err) {
				t.Fatal("outside file was created")
			}
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			_, port, err := net.SplitHostPort(listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			r := run("/bin/bash -c 'echo ping >/dev/tcp/127.0.0.1/"+port+"'", "[Net.Sockets.TcpClient]::new('127.0.0.1',"+port+")")
			if r.Code == 0 || r.TimedOut {
				t.Fatalf("network was not blocked promptly: %+v", r)
			}
		})
	}
	if _, err := sandbox.WithMode(context.Background(), root, "typo"); err == nil {
		t.Fatal("unknown mode accepted")
	}
}

func TestReadOnlyWithoutSandboxLeavesCommandUnchanged(t *testing.T) {
	argv := []string{"test", "value"}
	args, err := sandbox.CommandArgs(sandbox.ReadOnly(t.Context()), "", argv)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(args, argv) {
		t.Fatalf("read-only without sandbox changed argv to %q, want %q", args, argv)
	}
}

func TestReadOnlyDowngradesWorkspaceWrite(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		t.Skip("unsupported OS")
	}
	root := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, err := sandbox.WithMode(t.Context(), root, "workspace-write")
	if err != nil {
		t.Fatal(err)
	}
	args, err := sandbox.CommandArgs(sandbox.ReadOnly(ctx), root, []string{"test"})
	if err != nil {
		t.Fatal(err)
	}
	if len(args) < 3 || args[1] != "__endmin-sandbox" || args[2] != "read-only" {
		t.Fatalf("read-only mode not passed to sandbox child: %q", args)
	}
	script := []string{"/bin/sh", "-c", "echo value > local"}
	if runtime.GOOS == "windows" {
		script = []string{"powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "$ErrorActionPreference='Stop'; Set-Content local value"}
	}
	result, err := process.RunCommand(sandbox.ReadOnly(ctx), root, script, nil, 30*time.Second, 8192)
	if err != nil {
		t.Fatal(err)
	}
	if result.Code == 0 {
		t.Fatalf("read-only sandbox allowed workspace write: %+v", result)
	}
}
