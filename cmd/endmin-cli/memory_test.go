package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
)

// memoryRun invokes the memory subcommand with stdin and returns its output.
func memoryRun(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := runMemory(args, strings.NewReader(stdin), &out)
	return out.String(), err
}

// memoryArgs builds one subcommand invocation: the subcommand, the shared
// --agent-dir/--cwd flags, then any per-case flags and the trailing positional.
func memoryArgs(sub, agentDir, cwd string, rest ...string) []string {
	args := make([]string, 0, len(rest)+5)
	args = append(args, sub, "--agent-dir", agentDir, "--cwd", cwd)
	return append(args, rest...)
}

// memoryRepo is a git checkout the CLI resolves the repository identity from.
func memoryRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return dir
}

func TestMemoryCliRoundTrip(t *testing.T) {
	agentDir := t.TempDir()
	repo := memoryRepo(t)
	mem := func(sub string, rest ...string) []string { return memoryArgs(sub, agentDir, repo, rest...) }

	if _, err := memoryRun(t, "prefer small reviewable diffs\n", mem("set-instructions", "--scope", "user", "-")...); err != nil {
		t.Fatalf("set-instructions: %v", err)
	}
	if _, err := memoryRun(t, "table tests only\n", mem("set-rule", "--scope", "user", "--name", "tests", "--glob", "**/*_test.go", "-")...); err != nil {
		t.Fatalf("set-rule: %v", err)
	}
	show, err := memoryRun(t, "", mem("show", "--scope", "user")...)
	if err != nil {
		t.Fatalf("show: %v", err)
	}
	for _, want := range []string{"scope: user", "prefer small reviewable diffs", "rules: 1", "tests (**/*_test.go): table tests only"} {
		if !strings.Contains(show, want) {
			t.Fatalf("show output has no %q:\n%s", want, show)
		}
	}
	// The repo scope is independent: nothing written to user scope leaks into it.
	repoShow, err := memoryRun(t, "", mem("show", "--scope", "repo")...)
	if err != nil {
		t.Fatalf("show repo: %v", err)
	}
	if strings.Contains(repoShow, "prefer small reviewable diffs") || !strings.Contains(repoShow, "rules: 0") {
		t.Fatalf("repo scope leaked user memory:\n%s", repoShow)
	}
	if _, err := memoryRun(t, "", mem("set-rule", "--scope", "user", "--name", "tests", "--delete")...); err != nil {
		t.Fatalf("delete rule: %v", err)
	}
	if show, err := memoryRun(t, "", mem("show", "--scope", "user")...); err != nil || !strings.Contains(show, "rules: 0") {
		t.Fatalf("rule after delete = %q (%v)", show, err)
	}
}

// TestMemoryCliWritesOneFileOutsideTheRepo guards both strict divergences at the
// CLI boundary: the store is one file under the agent directory and the project
// repository is never touched.
func TestMemoryCliWritesOneFileOutsideTheRepo(t *testing.T) {
	agentDir := t.TempDir()
	repo := memoryRepo(t)
	mem := func(sub string, rest ...string) []string { return memoryArgs(sub, agentDir, repo, rest...) }
	before := treeSnapshot(t, repo)
	if _, err := memoryRun(t, "curated\n", mem("set-instructions", "--scope", "repo", "-")...); err != nil {
		t.Fatalf("set-instructions: %v", err)
	}
	if _, err := memoryRun(t, "", mem("consolidate")...); err != nil {
		t.Fatalf("consolidate: %v", err)
	}
	if after := treeSnapshot(t, repo); !equalSnapshots(before, after) {
		t.Fatalf("the memory CLI changed the repository: before %v after %v", before, after)
	}
	entries, err := os.ReadDir(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != memory.DBName && entry.Name() != memory.DBName+".lock" {
			t.Fatalf("unexpected file %q in the agent directory", entry.Name())
		}
	}
	info, err := os.Stat(filepath.Join(agentDir, memory.DBName))
	if err != nil {
		t.Fatalf("stat memory.db: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("memory.db mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestMemoryCliClearRequiresAScopeAndIsIsolated(t *testing.T) {
	agentDir := t.TempDir()
	repo := memoryRepo(t)
	mem := func(sub string, rest ...string) []string { return memoryArgs(sub, agentDir, repo, rest...) }
	if _, err := memoryRun(t, "", mem("clear")...); err == nil {
		t.Fatal("clear without --scope must fail")
	}
	if _, err := memoryRun(t, "user rules\n", mem("set-instructions", "--scope", "user", "-")...); err != nil {
		t.Fatal(err)
	}
	if _, err := memoryRun(t, "repo rules\n", mem("set-instructions", "--scope", "repo", "-")...); err != nil {
		t.Fatal(err)
	}
	if _, err := memoryRun(t, "", mem("clear", "--scope", "repo")...); err != nil {
		t.Fatalf("clear repo: %v", err)
	}
	user, err := memoryRun(t, "", mem("show", "--scope", "user")...)
	if err != nil || !strings.Contains(user, "user rules") {
		t.Fatalf("clearing repo memory must keep user memory: %q (%v)", user, err)
	}
	repoShow, err := memoryRun(t, "", mem("show", "--scope", "repo")...)
	if err != nil || strings.Contains(repoShow, "repo rules") {
		t.Fatalf("repo scope after clear = %q (%v)", repoShow, err)
	}
}

func TestMemoryCliConsolidateFoldsTheJournal(t *testing.T) {
	agentDir := t.TempDir()
	repo := memoryRepo(t)
	mem := func(sub string, rest ...string) []string { return memoryArgs(sub, agentDir, repo, rest...) }
	identity, err := memory.ResolveRepoID(repo)
	if err != nil {
		t.Fatal(err)
	}
	store, err := memory.Open(agentDir, identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AppendObservation(memory.Observation{RunID: "run-1", Stage: "execute", Summary: "bounded the retry loop"}, true); err != nil {
		t.Fatalf("append observation: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := memoryRun(t, "", mem("consolidate")...)
	if err != nil {
		t.Fatalf("consolidate: %v", err)
	}
	if !strings.Contains(out, "1 topics") || !strings.Contains(out, "0 pending runs") {
		t.Fatalf("consolidate output = %q", out)
	}
	show, err := memoryRun(t, "", mem("show", "--scope", "repo")...)
	if err != nil || !strings.Contains(show, "recent-work") {
		t.Fatalf("consolidated index = %q (%v)", show, err)
	}
	// The journal is cleared, so the learned topic carries the observation now.
	reopened, err := memory.Open(agentDir, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	}()
	topic, found, err := reopened.Topic(memory.ScopeRepo, "recent-work")
	if err != nil || !found || !strings.Contains(topic.Content, "bounded the retry loop") {
		t.Fatalf("consolidated topic = %+v (found %v, err %v)", topic, found, err)
	}
	if entries, err := reopened.Observations(); err != nil || len(entries) != 0 {
		t.Fatalf("journal after consolidate = %+v (%v)", entries, err)
	}
}

func TestMemoryCliRejectsBadArguments(t *testing.T) {
	agentDir := t.TempDir()
	repo := memoryRepo(t)
	cases := [][]string{
		{"memory"},
		{"memory", "bogus"},
		{"memory", "show", "--agent-dir", agentDir, "--cwd", repo, "extra"},
		{"memory", "show", "--scope", "global", "--agent-dir", agentDir, "--cwd", repo},
		{"memory", "set-rule", "--agent-dir", agentDir, "--cwd", repo},
		{"memory", "set-rule", "--name", "x", "--delete", "--agent-dir", agentDir, "--cwd", repo, "content"},
		{"memory", "set-instructions", "--agent-dir", agentDir, "--cwd", repo, "one", "two"},
		{"memory", "clear", "--agent-dir", agentDir, "--cwd", repo},
	}
	for _, args := range cases {
		if err := run(args); err == nil {
			t.Fatalf("%v must fail", args)
		}
	}
}

// treeSnapshot maps every file under root to its content, so a test can prove a
// command never touched the project.
func treeSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			out[path] = "dir"
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		out[path] = string(data)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}

func equalSnapshots(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}
