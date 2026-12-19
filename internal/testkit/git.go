package testkit

import (
	"os"
	"os/exec"
	"testing"
)

func GitRepo(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	InitGit(t, dir)
	return dir
}

// InitGit makes dir a Git repository with an empty commit.
func InitGit(t testing.TB, dir string) {
	t.Helper()
	RequireGit(t)
	Git(t, dir, "init", "-q")
	Git(t, dir, "-c", "user.email=test@example.com", "-c", "user.name=test", "commit", "-q", "--allow-empty", "-m", "init")
}

// quietGit keeps a commit from starting git's maintenance in the background,
// which goes on changing .git while a test compares it.
func quietGit() []string {
	return []string{"-c", "maintenance.auto=false", "-c", "gc.auto=0"}
}

func Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append(quietGit(), args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// RequireGit skips the test when git is not on PATH.
func RequireGit(t testing.TB) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
}
