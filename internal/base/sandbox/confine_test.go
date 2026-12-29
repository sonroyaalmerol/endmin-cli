package sandbox_test

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
)

// fakeHome is a home directory with a project, tool caches and credentials.
// Policies always allow the temporary directory, so it lies elsewhere.
func fakeHome(t *testing.T) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.MkdirTemp(cwd, "home-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Error(err)
		}
	})
	for _, name := range []string{
		"project/.git/HEAD", "project/main.go", "notes.txt", ".cache/kept", ".npmrc",
		".ssh/id_ed25519", ".ssh/id_ed25519.pub", ".ssh/known_hosts", ".aws/credentials", ".aws/config",
		".config/gcloud/token", ".config/app/settings",
		".agent/settings.db", ".agent/skills/one", ".agent/tmp/spill",
	} {
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("text"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func TestAConfinedCommandBuildsButReachesNoCredentials(t *testing.T) {
	if !sandbox.Enforced() {
		t.Skip("this system enforces no policy")
	}
	home := fakeHome(t)
	project := filepath.Join(home, "project")
	ctx := sandbox.Confine(t.Context(), func() (sandbox.Policy, bool) {
		return sandbox.ForBuilds(home, filepath.Join(home, ".agent"), []string{}, project), true
	})
	helper := sandboxHelperPath(t, project)
	run := func(args ...string) process.RunResult {
		t.Helper()
		result, err := process.RunCommand(ctx, project, append([]string{helper, helperCommand}, args...), nil, 30*time.Second, 8192)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	}()
	in := func(name string) string { return filepath.Join(home, name) }
	for _, allowed := range [][]string{
		{"read", in("notes.txt")}, {"read", in(".npmrc")}, {"read", in(".ssh/id_ed25519.pub")}, {"read", in(".ssh/known_hosts")},
		{"read", in(".aws/config")}, {"read", in(".config/app/settings")}, {"read", in(".agent/skills/one")}, {"read", in(".agent/tmp/spill")},
		{"write", "out.txt", "x"}, {"write", in(".cache/new"), "x"}, {"write", filepath.Join(t.TempDir(), "scratch"), "x"}, {"write", os.DevNull, "x"},
		{"rename", "out.txt", in(".cache/moved")}, {"dial", listener.Addr().String()},
	} {
		if r := run(allowed...); r.Code != 0 {
			t.Errorf("%q: %+v, want it allowed", allowed, r)
		}
	}
	for _, denied := range [][]string{
		{"read", in(".ssh/id_ed25519")}, {"read", in(".aws/credentials")}, {"read", in(".config/gcloud/token")}, {"read", in(".agent/settings.db")},
		{"write", in("notes.txt"), "x"}, {"write", in(".bashrc"), "x"}, {"write", in(".agent/settings.db"), "x"},
	} {
		if r := run(denied...); r.Code == 0 || !strings.Contains(r.Stderr, sandbox.DeniedNote) {
			t.Errorf("%q: %+v, want it refused with the reason", denied, r)
		}
	}
	ctx = sandbox.Unconfined(ctx)
	if r := run("write", in("notes.txt"), "x"); r.Code != 0 {
		t.Errorf("an approved command: %+v, want it free", r)
	}
}

func TestAPolicyCoversTheCheckoutButNeverTheHomeDirectory(t *testing.T) {
	home := fakeHome(t)
	nested := filepath.Join(home, "project", "web")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	policy := sandbox.ForBuilds(home, "", []string{"GOCACHE=" + home}, nested)
	if !slices.Contains(policy.Write, filepath.Join(home, "project")) {
		t.Errorf("write = %q, want the whole checkout, as a build of a part may write beside it", policy.Write)
	}
	if err := os.MkdirAll(filepath.Join(home, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(home, "notes")
	if err := os.MkdirAll(notes, 0o700); err != nil {
		t.Fatal(err)
	}
	policy = sandbox.ForBuilds(home, "", []string{"GOCACHE=" + home}, notes)
	if slices.Contains(policy.Write, home) {
		t.Errorf("write = %q, want no home directory although it is a checkout and a cache", policy.Write)
	}
}

func TestAConfinedLinkedWorktreeReachesTheRepositoryItShares(t *testing.T) {
	home := fakeHome(t)
	shared := filepath.Join(home, "project", ".git")
	private := filepath.Join(shared, "worktrees", "two")
	linked := filepath.Join(home, "two")
	for _, dir := range []string{private, linked} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for path, text := range map[string]string{filepath.Join(linked, ".git"): "gitdir: " + private + "\n", filepath.Join(private, "commondir"): "../..\n"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if policy := sandbox.ForBuilds(home, "", nil, linked); !slices.Contains(policy.Write, shared) || !slices.Contains(policy.Write, linked) {
		t.Errorf("write = %q, want the worktree and %s", policy.Write, shared)
	}
}
