package changes

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// What a called workflow committed counts, as does what it left uncommitted;
// what was already changed before, and stayed so, does not.
func TestSinceSeesCommittedAndUncommittedChanges(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "init", "-q")
	write(t, dir, "a.go", "a")
	write(t, dir, "b.go", "b")
	write(t, dir, "c.go", "c")
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-qm", "init")
	write(t, dir, "dirty.go", "before the call")
	before, err := Take(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.go", "committed by the callee")
	run(t, dir, "commit", "-qam", "callee")
	write(t, dir, "b.go", "left uncommitted")
	write(t, dir, "new.go", "untracked")
	got, err := Since(t.Context(), dir, before)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.go", "b.go", "new.go"}; !slices.Equal(got, want) {
		t.Fatalf("changed = %v, want %v", got, want)
	}
}

// A file moved with git mv is gone from where it was: both paths changed.
func TestUncommittedHoldsBothPathsOfARename(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "init", "-q")
	write(t, dir, "old.go", "a")
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-qm", "init")
	run(t, dir, "mv", "old.go", "new.go")
	got, err := Uncommitted(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if got["old.go"] != "-" || got["new.go"] == "" || got["new.go"] == "-" {
		t.Fatalf("uncommitted = %v, want the gone source and the new file", got)
	}
}
