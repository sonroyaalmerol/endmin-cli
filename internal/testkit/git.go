package testkit

import (
	"os"
	"os/exec"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

const fixtureCommitYear = 2000

var fixtureCommitTime = time.Date(fixtureCommitYear, time.January, 1, 0, 0, 0, 0, time.UTC)

func GitRepo(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	InitGit(t, dir)
	return dir
}

// InitGit makes dir a Git repository with an empty commit.
func InitGit(t testing.TB, dir string) {
	t.Helper()
	GitInitEmpty(t, dir)
	gitCommit(t, GitWorktree(t, dir), "init", gogit.CommitOptions{})
}

func GitInitEmpty(t testing.TB, dir string) {
	t.Helper()
	if _, err := gogit.PlainInit(dir, false); err != nil {
		t.Fatalf("init a repository in %s: %v", dir, err)
	}
}

func GitInitBranch(t testing.TB, dir, branch, remoteURL string) {
	t.Helper()
	repo, err := gogit.PlainInitWithOptions(dir, &gogit.PlainInitOptions{
		InitOptions: gogit.InitOptions{DefaultBranch: plumbing.NewBranchReferenceName(branch)},
	})
	if err != nil {
		t.Fatalf("init a repository on %s in %s: %v", branch, dir, err)
	}
	if _, err := repo.CreateRemote(&config.RemoteConfig{Name: gogit.DefaultRemoteName, URLs: []string{remoteURL}}); err != nil {
		t.Fatalf("add the remote %s: %v", remoteURL, err)
	}
	gitCommit(t, GitWorktree(t, dir), "init", gogit.CommitOptions{})
}

func GitCommitAll(t testing.TB, dir, msg string) {
	t.Helper()
	wt := GitWorktree(t, dir)
	if err := wt.AddWithOptions(&gogit.AddOptions{All: true}); err != nil {
		t.Fatalf("stage the changes in %s: %v", dir, err)
	}
	gitCommit(t, wt, msg, gogit.CommitOptions{})
}

func GitCommitTracked(t testing.TB, dir, msg string) {
	t.Helper()
	gitCommit(t, GitWorktree(t, dir), msg, gogit.CommitOptions{All: true})
}

func GitOpen(t testing.TB, dir string) *gogit.Repository {
	t.Helper()
	repo, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatalf("open the repository in %s: %v", dir, err)
	}
	return repo
}

func GitWorktree(t testing.TB, dir string) *gogit.Worktree {
	t.Helper()
	wt, err := GitOpen(t, dir).Worktree()
	if err != nil {
		t.Fatalf("open the working tree of %s: %v", dir, err)
	}
	return wt
}

func gitCommit(t testing.TB, wt *gogit.Worktree, msg string, opts gogit.CommitOptions) {
	t.Helper()
	opts.AllowEmptyCommits = true
	opts.Author = &object.Signature{Name: "test", Email: "test@example.com", When: fixtureCommitTime}
	if _, err := wt.Commit(msg, &opts); err != nil {
		t.Fatalf("commit %q: %v", msg, err)
	}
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
