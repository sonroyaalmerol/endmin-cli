package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/requests"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

// onlyBrew leaves this process a PATH with a shell and a Homebrew that
// "installs" a program by writing it there.
func onlyBrew(t *testing.T, brew string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in package manager is a shell script")
	}
	dir := t.TempDir()
	for _, name := range []string{"sh", "bash", "cat", "chmod", "uname", "id", "tr", "sed", "grep"} {
		if path, err := exec.LookPath(name); err == nil {
			if err := os.Symlink(path, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "brew"), []byte("#!/bin/sh\nd='"+dir+"'\n"+brew+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", dir)
}

func TestAMissingProgramIsInstalledWithoutAskingWhereNoRightsAreNeeded(t *testing.T) {
	f, o := screened(t, nil)
	onlyBrew(t, `[ "$1 $2" = "install rust" ] && printf '#!/bin/sh\necho here\n' > "$d/cargo" && chmod 700 "$d/cargo"`)
	ctx := base.WithProgramGetter(t.Context(), f.host.programs.Get)
	result, err := process.RunCommand(ctx, "", []string{"cargo"}, nil, 0, 0)
	if err != nil || strings.TrimSpace(result.Stdout) != "here" {
		t.Fatalf("after installing: %+v, %v", result, err)
	}
	if asked := o.asked(); len(asked) != 0 {
		t.Fatalf("asked %q", asked)
	}
}

func TestAnInstallThatNeedsAdministratorRightsIsAskedAbout(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root needs no rights")
	}
	f, o := screened(t, nil, requests.OptionWithout)
	onlyBrew(t, `exit 1`)
	dir := os.Getenv("PATH")
	if err := os.Remove(filepath.Join(dir, "brew")); err != nil {
		t.Fatal(err)
	}
	manager, want := "apt-get", "apt-get install -y cargo"
	if runtime.GOOS == "darwin" {
		manager, want = "port", "port -N install cargo"
	}
	for _, name := range []string{manager, "sudo"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.host.programs.Get(t.Context(), "cargo"); err == nil {
		t.Fatal("declined, and yet there")
	}
	if asked := o.asked(); len(asked) != 1 || !strings.Contains(asked[0], want) {
		t.Fatalf("asked %q", asked)
	}
}

func TestAMissingProgramIsAskedAboutOnce(t *testing.T) {
	f, o := screened(t, nil, requests.OptionWithout)
	onlyBrew(t, `echo "no network" >&2; exit 1`)
	ctx := base.WithProgramGetter(t.Context(), f.host.programs.Get)
	for range 2 {
		if _, err := process.RunCommand(ctx, "", []string{"cargo"}, nil, 0, 0); err == nil || !strings.Contains(err.Error(), "not installed") {
			t.Fatalf("declined = %v", err)
		}
	}
	if asked := o.asked(); len(asked) != 1 || !strings.Contains(asked[0], "no network") {
		t.Fatalf("asked %q", asked)
	}
	if _, err := process.RunCommand(ctx, "", []string{"no-such-program-at-all"}, nil, 0, 0); err == nil || len(o.asked()) != 1 {
		t.Fatalf("asked about a program nobody knows: %v", err)
	}
}

func TestNobodyInstallsOnASharedServer(t *testing.T) {
	f, o := screened(t, nil, requests.OptionInstall)
	f.host.programs.NoInstalls = true
	onlyBrew(t, `exit 1`)
	if err := f.host.programs.Get(t.Context(), "cargo"); err == nil || !strings.Contains(err.Error(), "https://") || len(o.asked()) != 0 {
		t.Fatalf("%v, asked %q", err, o.asked())
	}
}

// A coding session needs no git: go-git does its work, and nobody is asked
// to install it.
func TestACodingSessionNeedsNoGit(t *testing.T) {
	f, o := screened(t, nil, requests.OptionWithout)
	onlyBrew(t, `exit 1`)
	if err := f.host.StartWith("what does this project do?", Attached{}); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "the first turn")
	if asked := o.asked(); len(asked) != 0 {
		t.Fatalf("asked %q", asked)
	}
}

func TestInstallationFailureUsesTechnicianAdviceOnce(t *testing.T) {
	t.Setenv("INSTALL_TEST_KEY", "fixture")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(body), "offline mirror") || !strings.Contains(string(body), "diagnose-local") {
			t.Errorf("expected the installer failure and technician model, got %s, %v", body, err)
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, testkit.LLMSubmitValue("## Findings\nPackage mirror unreachable.\n\n## Changes\nNone.\n", "done", `{"next":["Check mirror connectivity."]}`)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	f, o := screened(t, func(opts *Options) {
		opts.Models = spec.ModelConfig{Providers: map[string]spec.Provider{"fixture": {BaseURL: server.URL, APIKeyEnv: "INSTALL_TEST_KEY", Tools: spec.BoolPtr(true), JSONSchema: spec.BoolPtr(true)}}, Roles: map[spec.Role][]string{spec.Technician: {"fixture/diagnose-local"}}}
	}, requests.OptionWithout)
	onlyBrew(t, `echo "offline mirror" >&2; exit 1`)
	ctx := base.WithProgramGetter(t.Context(), f.host.programs.Get)
	for range 2 {
		if _, err := process.RunCommand(ctx, f.host.Cwd(), []string{"cargo", "test"}, nil, 0, 0); err == nil {
			t.Fatal("missing runner unexpectedly started")
		}
	}
	if got := o.asked(); len(got) != 1 || !strings.Contains(got[0], "Check mirror connectivity") {
		t.Fatalf("expected one recovery prompt with technician advice, got %q", got)
	}
}

func TestMissingSandboxRunnerReachesInstallerBeforeChildStarts(t *testing.T) {
	root := t.TempDir()
	ctx, err := sandbox.WithMode(t.Context(), root, "workspace-write")
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	ctx = base.WithProgramGetter(ctx, func(ctx context.Context, program string) error {
		calls = append(calls, program)
		return os.ErrPermission
	})
	_, err = process.RunCommand(ctx, root, []string{"endmin-missing-runner-for-test"}, nil, 0, 0)
	if !errors.Is(err, os.ErrPermission) || len(calls) != 1 || calls[0] != "endmin-missing-runner-for-test" {
		t.Fatalf("installer calls = %q, err = %v", calls, err)
	}
}

func TestPrepareRunnerThroughBridge(t *testing.T) {
	f, o := screened(t, nil)
	inRun(t, f.host, workflow.StageExecute)
	onlyBrew(t, `[ "$1 $2" = "install rust" ] && printf '#!/bin/sh\nexit 42\n' > "$d/cargo" && chmod 700 "$d/cargo"`)
	for range 2 {
		result, err := callBridgeTool(t, f.host, toolloop.ProjectCheckToolName, map[string]any{"kind": "prepare", "runner": "cargo"})
		if err != nil || result.IsError || !strings.Contains(result.Text, "cargo is available") {
			t.Fatalf("prepare: %+v %v", result, err)
		}
	}
	if len(o.asked()) != 0 {
		t.Fatalf("asked %q", o.asked())
	}
}
