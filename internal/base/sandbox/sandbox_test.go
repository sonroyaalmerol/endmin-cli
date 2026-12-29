package sandbox_test

import (
	"context"
	"fmt"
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

const helperCommand = "__sandbox-test-helper"

func TestMain(m *testing.M) {
	sandbox.Main()
	if len(os.Args) > 1 && os.Args[1] == helperCommand {
		if err := runHelper(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runHelper(args []string) error {
	switch args[0] {
	case "ready":
		_, err := fmt.Println("ready")
		return err
	case "write":
		return os.WriteFile(args[1], []byte(args[2]), 0o600)
	case "read":
		_, err := os.ReadFile(args[1])
		return err
	case "rename":
		return os.Rename(args[1], args[2])
	case "dial":
		conn, err := net.DialTimeout("tcp", args[1], 2*time.Second)
		if err != nil {
			return err
		}
		return conn.Close()
	}
	return fmt.Errorf("unknown helper command %q", args[0])
}

func sandboxHelperPath(t *testing.T, root string) string {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		return executable
	}
	binary, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "sandbox-helper.exe")
	if err := os.WriteFile(path, binary, 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSandboxBoundaries(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		t.Skip("unsupported OS")
	}
	parent := t.TempDir()
	root := filepath.Join(parent, "project with spaces")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	helper := sandboxHelperPath(t, root)
	for _, mode := range []string{"read-only", "workspace-write"} {
		t.Run(mode, func(t *testing.T) {
			ctx, err := sandbox.WithMode(t.Context(), root, mode)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := sandbox.CommandArgs(ctx, parent, []string{"test"}); err == nil {
				t.Fatal("accepted working directory outside project")
			}
			run := func(args ...string) process.RunResult {
				r, err := process.RunCommand(ctx, root, append([]string{helper, helperCommand}, args...), nil, 30*time.Second, 8192)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			if r := run("ready"); r.Code != 0 || strings.TrimSpace(r.Stdout) != "ready" {
				t.Fatalf("sandbox launch: %+v", r)
			}
			if r := run("write", "local", "value"); (r.Code == 0) != (mode == "workspace-write") {
				t.Fatalf("local write: %+v", r)
			}
			if mode == "workspace-write" {
				data, err := os.ReadFile(filepath.Join(root, "local"))
				if err != nil || string(data) != "value" {
					t.Fatalf("workspace file %q: %v", data, err)
				}
			}
			if r := run("write", filepath.Join("..", "outside"), "value"); r.Code == 0 {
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
			r := run("dial", listener.Addr().String())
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

func TestReadOnlySandboxAllowsWritesToTheNullDevice(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the null device is not a file here")
	}
	root := t.TempDir()
	ctx, err := sandbox.WithMode(t.Context(), root, "read-only")
	if err != nil {
		t.Fatal(err)
	}
	result, err := process.RunCommand(ctx, root, []string{sandboxHelperPath(t, root), helperCommand, "write", os.DevNull, "value"}, nil, 30*time.Second, 8192)
	if err != nil {
		t.Fatal(err)
	}
	if result.Code != 0 {
		t.Fatalf("write to the null device: %+v, want it allowed", result)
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
	helper := sandboxHelperPath(t, root)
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
	result, err := process.RunCommand(sandbox.ReadOnly(ctx), root, []string{helper, helperCommand, "write", "local", "value"}, nil, 30*time.Second, 8192)
	if err != nil {
		t.Fatal(err)
	}
	if result.Code == 0 {
		t.Fatalf("read-only sandbox allowed workspace write: %+v", result)
	}
}
