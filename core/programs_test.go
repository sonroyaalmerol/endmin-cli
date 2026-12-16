package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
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

func TestAMissingProgramIsInstalledOnceTheUserAgrees(t *testing.T) {
	f, o := screened(t, nil, optionInstall)
	onlyBrew(t, `[ "$1 $2" = "install rust" ] && printf '#!/bin/sh\necho here\n' > "$d/cargo" && chmod 700 "$d/cargo"`)
	ctx := base.WithProgramGetter(t.Context(), f.host.getProgram)
	result, err := base.RunCommand(ctx, "", []string{"cargo"}, nil, 0, 0)
	if err != nil || strings.TrimSpace(result.Stdout) != "here" {
		t.Fatalf("after installing: %+v, %v", result, err)
	}
	if asked := o.asked(); len(asked) != 1 || !strings.Contains(asked[0], "brew install rust") {
		t.Fatalf("asked %q", asked)
	}
}

func TestAMissingProgramIsAskedAboutOnce(t *testing.T) {
	f, o := screened(t, nil, optionInstall, optionWithout)
	onlyBrew(t, `echo "no network" >&2; exit 1`)
	ctx := base.WithProgramGetter(t.Context(), f.host.getProgram)
	for range 2 {
		if _, err := base.RunCommand(ctx, "", []string{"cargo"}, nil, 0, 0); err == nil || !strings.Contains(err.Error(), "not installed") {
			t.Fatalf("declined = %v", err)
		}
	}
	// Once about installing, and once when that failed.
	if asked := o.asked(); len(asked) != 2 || !strings.Contains(asked[1], "no network") {
		t.Fatalf("asked %q", asked)
	}
	if _, err := base.RunCommand(ctx, "", []string{"no-such-program-at-all"}, nil, 0, 0); err == nil || len(o.asked()) != 2 {
		t.Fatalf("asked about a program nobody knows: %v", err)
	}
}

func TestNobodyInstallsOnASharedServer(t *testing.T) {
	f, o := screened(t, nil, optionInstall)
	f.host.opts.NoInstalls = true
	onlyBrew(t, `exit 1`)
	if err := f.host.getProgram(t.Context(), "cargo"); err == nil || !strings.Contains(err.Error(), "https://") || len(o.asked()) != 0 {
		t.Fatalf("%v, asked %q", err, o.asked())
	}
}

// Without git a coding session still works, and says what is missing.
func TestACodingSessionGoesOnWithoutGit(t *testing.T) {
	f, o := screened(t, nil, optionWithout)
	onlyBrew(t, `exit 1`)
	if err := f.host.StartWith("what does this project do?", Attached{}); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "the first turn")
	if asked := o.asked(); len(asked) != 1 || !strings.Contains(asked[0], "git is not installed") || !strings.Contains(asked[0], "brew install git") {
		t.Fatalf("asked %q", asked)
	}
}
