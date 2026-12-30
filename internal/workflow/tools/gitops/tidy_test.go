package gitops_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/gitops"
)

func TestOnlyIdleCheckoutsTheRemoteHasGo(t *testing.T) {
	testkit.RequireGit(t)
	root, remote := t.TempDir(), t.TempDir()
	run := func(dir string, args ...string) {
		t.Helper()
		testkit.Git(t, dir, append([]string{"-c", "user.name=u", "-c", "user.email=u@example.com"}, args...)...)
	}
	run(remote, "init", "-q")
	run(remote, "commit", "-q", "--allow-empty", "-m", "init")
	for _, name := range []string{"done", "edited", "ahead", "branch", "stashed"} {
		run(root, "clone", "-q", remote, name)
	}
	write := func(name string) {
		must.OK(t, os.WriteFile(filepath.Join(root, name, "a.txt"), []byte("x"), 0o600))
	}
	write("edited")
	run(filepath.Join(root, "ahead"), "commit", "-q", "--allow-empty", "-m", "mine")
	run(filepath.Join(root, "branch"), "checkout", "-q", "-b", "side")
	run(filepath.Join(root, "branch"), "commit", "-q", "--allow-empty", "-m", "mine")
	run(filepath.Join(root, "branch"), "checkout", "-q", "-")
	write("stashed")
	run(filepath.Join(root, "stashed"), "stash", "-q", "-u")
	now, keep := time.Now(), 90*24*time.Hour
	if removed, err := gitops.TidyCheckouts(t.Context(), root, os.Environ(), now, keep); err != nil || removed != 0 {
		t.Fatalf("removed %d recent checkouts, %v", removed, err)
	}
	if removed, err := gitops.TidyCheckouts(t.Context(), root, os.Environ(), now.Add(keep+time.Hour), keep); err != nil || removed != 1 {
		t.Fatalf("removed %d, %v; want only the one without anything of its own", removed, err)
	}
	if _, err := os.Stat(filepath.Join(root, "done")); !os.IsNotExist(err) {
		t.Fatalf("the finished checkout stayed: %v", err)
	}
}
