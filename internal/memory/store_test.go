package memory

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func openStore(t *testing.T) (*Store, string) {
	t.Helper()
	agentDir := t.TempDir()
	repo, err := ResolveRepoID(t.Context(), t.TempDir())
	if err != nil {
		t.Fatalf("resolve repo: %v", err)
	}
	store, err := Open(agentDir, repo)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	return store, agentDir
}

func listFiles(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		out = append(out, rel)
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	return out
}

// TestStoreWritesOneFileOnly guards the HDD constraint: however much memory is
// written, the agent directory gains exactly one file.
func TestStoreWritesOneFileOnly(t *testing.T) {
	store, agentDir := openStore(t)
	for i := range 8 {
		if err := store.SetTopic(ScopeRepo, Topic{Slug: fmt.Sprintf("topic-%d", i), Content: "note"}); err != nil {
			t.Fatalf("set topic: %v", err)
		}
		if err := store.SetRule(ScopeRepo, Rule{Name: fmt.Sprintf("rule-%d", i), Content: "be careful"}); err != nil {
			t.Fatalf("set rule: %v", err)
		}
	}
	if err := store.SetInstructions(ScopeUser, "prefer small diffs"); err != nil {
		t.Fatalf("set instructions: %v", err)
	}
	files := listFiles(t, agentDir)
	// The base log keeps one file per store plus its advisory lock; nothing else
	// may appear, and in particular no per-topic or per-rule file.
	for _, file := range files {
		if file != DBName && file != DBName+".lock" {
			t.Fatalf("unexpected file %q in the agent dir (files: %v)", file, files)
		}
	}
	if len(files) == 0 || files[0] != DBName {
		t.Fatalf("agent dir files = %v, want %q first", files, DBName)
	}
	info, err := os.Stat(filepath.Join(agentDir, DBName))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
}

// TestStoreRoundTrip covers the read/write contract the renderer and tools rely
// on, including that a topic write also maintains its index line.
func TestStoreRoundTrip(t *testing.T) {
	store, _ := openStore(t)
	if err := store.SetInstructions(ScopeUser, "always run gofmt"); err != nil {
		t.Fatalf("set instructions: %v", err)
	}
	if got, err := store.Instructions(ScopeUser); err != nil || got != "always run gofmt" {
		t.Fatalf("instructions = %q, %v", got, err)
	}
	if err := store.SetRule(ScopeRepo, Rule{Name: "tests", Globs: []string{"**/*_test.go"}, Content: "table tests"}); err != nil {
		t.Fatalf("set rule: %v", err)
	}
	rules, err := store.Rules(ScopeRepo)
	if err != nil || len(rules) != 1 || rules[0].Name != "tests" {
		t.Fatalf("rules = %+v, %v", rules, err)
	}
	if rules[0].UpdatedAt.IsZero() {
		t.Fatal("rule lost its timestamp")
	}
	if err := store.SetTopic(ScopeRepo, Topic{Slug: "Build Ops", Content: "# Build\nuse make check"}); err != nil {
		t.Fatalf("set topic: %v", err)
	}
	topic, found, err := store.Topic(ScopeRepo, "build-ops")
	if err != nil || !found {
		t.Fatalf("topic = %+v, %v, %v", topic, found, err)
	}
	if topic.Kind != TopicCurated {
		t.Fatalf("kind = %q, want %q", topic.Kind, TopicCurated)
	}
	index, err := store.Index(ScopeRepo)
	if err != nil || len(index) != 1 || index[0].Slug != "build-ops" {
		t.Fatalf("index = %+v, %v", index, err)
	}
	if index[0].Hook != "Build" {
		t.Fatalf("hook = %q, want the first content line", index[0].Hook)
	}
	if err := store.DeleteTopic(ScopeRepo, "build-ops"); err != nil {
		t.Fatalf("delete topic: %v", err)
	}
	if index, err = store.Index(ScopeRepo); err != nil || len(index) != 0 {
		t.Fatalf("index after delete = %+v, %v", index, err)
	}
	if err := store.DeleteRule(ScopeRepo, "tests"); err != nil {
		t.Fatalf("delete rule: %v", err)
	}
	if rules, err = store.Rules(ScopeRepo); err != nil || len(rules) != 0 {
		t.Fatalf("rules after delete = %+v, %v", rules, err)
	}
}

// TestStoreRejectsBeyondCaps keeps the injected block bounded.
func TestStoreRejectsBeyondCaps(t *testing.T) {
	store, _ := openStore(t)
	if err := store.SetInstructions(ScopeUser, strings.Repeat("x", MaxInstructionsBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized instructions error = %v, want ErrTooLarge", err)
	}
	if err := store.SetTopic(ScopeRepo, Topic{Slug: "big", Content: strings.Repeat("x", MaxTopicBytes+1)}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized topic error = %v, want ErrTooLarge", err)
	}
	for i := range MaxRules {
		if err := store.SetRule(ScopeUser, Rule{Name: fmt.Sprintf("r%02d", i), Content: "x"}); err != nil {
			t.Fatalf("set rule %d: %v", i, err)
		}
	}
	if err := store.SetRule(ScopeUser, Rule{Name: "overflow", Content: "x"}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("rule overflow error = %v, want ErrTooLarge", err)
	}
	// Replacing an existing rule at the limit must still work.
	if err := store.SetRule(ScopeUser, Rule{Name: "r00", Content: "updated"}); err != nil {
		t.Fatalf("replace rule at the cap: %v", err)
	}
	for i := range MaxTopics {
		if err := store.SetTopic(ScopeUser, Topic{Slug: fmt.Sprintf("t%02d", i), Content: "x"}); err != nil {
			t.Fatalf("set topic %d: %v", i, err)
		}
	}
	if err := store.SetTopic(ScopeUser, Topic{Slug: "overflow", Content: "x"}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("topic overflow error = %v, want ErrTooLarge", err)
	}
}

// TestStoreScopesAreIsolated proves the user memory survives a repo write and a
// repo clear.
func TestStoreScopesAreIsolated(t *testing.T) {
	store, _ := openStore(t)
	if err := store.SetInstructions(ScopeUser, "user note"); err != nil {
		t.Fatalf("set user: %v", err)
	}
	if err := store.SetInstructions(ScopeRepo, "repo note"); err != nil {
		t.Fatalf("set repo: %v", err)
	}
	if err := store.Clear(ScopeRepo); err != nil {
		t.Fatalf("clear repo: %v", err)
	}
	if got, err := store.Instructions(ScopeUser); err != nil || got != "user note" {
		t.Fatalf("user instructions = %q, %v", got, err)
	}
	if got, err := store.Instructions(ScopeRepo); err != nil || got != "" {
		t.Fatalf("repo instructions = %q, %v", got, err)
	}
	other := store.Repo()
	store.SetRepo(RepoIdentity{ID: "other", CanonicalRoot: "/elsewhere"})
	if got, err := store.Instructions(ScopeRepo); err != nil || got != "" {
		t.Fatalf("other repo instructions = %q, %v", got, err)
	}
	store.SetRepo(other)
	if _, found, err := store.Topic(ScopeUser, "missing"); err != nil || found {
		t.Fatalf("missing topic found = %v, %v", found, err)
	}
	if _, err := store.scopeKey("bogus"); !errors.Is(err, ErrNoScope) {
		t.Fatalf("bogus scope error = %v, want ErrNoScope", err)
	}
}

// TestStoreVersionAdvances keeps the bridge reminder honest: every logical write
// must move the version, and a reopen must see it.
func TestStoreVersionAdvances(t *testing.T) {
	store, agentDir := openStore(t)
	start := store.Version()
	if err := store.SetInstructions(ScopeUser, "first"); err != nil {
		t.Fatalf("set instructions: %v", err)
	}
	afterWrite := store.Version()
	if afterWrite <= start {
		t.Fatalf("version = %d after a write, want greater than %d", afterWrite, start)
	}
	reopened, err := Open(agentDir, store.Repo())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("close reopened: %v", err)
		}
	}()
	if got := reopened.Version(); got != afterWrite {
		t.Fatalf("reopened version = %d, want %d", got, afterWrite)
	}
}

// TestStoreJournalKeepsNewestAndCountsRuns covers the consolidation inputs: the
// journal stays inside its cap and runs are counted in the same transaction.
func TestStoreJournalKeepsNewestAndCountsRuns(t *testing.T) {
	store, _ := openStore(t)
	for i := range 4 {
		obs := Observation{RunID: fmt.Sprintf("run-%d", i), Stage: "execute", Summary: strings.Repeat("s", 12<<10)}
		if err := store.AppendObservation(obs, true); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	entries, err := store.Observations()
	if err != nil {
		t.Fatalf("observations: %v", err)
	}
	if len(entries) == 0 || len(entries) >= 4 {
		t.Fatalf("journal kept %d entries, want the newest few", len(entries))
	}
	if last := entries[len(entries)-1]; last.RunID != "run-3" {
		t.Fatalf("newest observation = %+v", last)
	}
	meta, found, err := store.ReadMeta()
	if err != nil || !found {
		t.Fatalf("meta = %+v, %v, %v", meta, found, err)
	}
	if meta.RunsSinceConsolidate != 4 {
		t.Fatalf("runs = %d, want 4", meta.RunsSinceConsolidate)
	}
	if err := store.SetJournal(nil); err != nil {
		t.Fatalf("clear journal: %v", err)
	}
	if entries, err = store.Observations(); err != nil || len(entries) != 0 {
		t.Fatalf("journal after clear = %+v, %v", entries, err)
	}
}

// TestStoreSnapshotIsConsistent checks the one-transaction render input.
func TestStoreSnapshotIsConsistent(t *testing.T) {
	store, _ := openStore(t)
	if err := store.SetInstructions(ScopeUser, "u"); err != nil {
		t.Fatalf("set user: %v", err)
	}
	if err := store.SetInstructions(ScopeRepo, "r"); err != nil {
		t.Fatalf("set repo: %v", err)
	}
	if err := store.SetTopic(ScopeRepo, Topic{Slug: "alpha", Content: "a"}); err != nil {
		t.Fatalf("set topic: %v", err)
	}
	if err := store.SetRule(ScopeUser, Rule{Name: "beta", Content: "b"}); err != nil {
		t.Fatalf("set rule: %v", err)
	}
	snap, err := store.Snapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if len(snap.RepoIndex) != 1 || snap.RepoIndex[0].Slug != "alpha" {
		t.Fatalf("repo index = %+v", snap.RepoIndex)
	}
	if len(snap.UserRules) != 1 || snap.UserRules[0].Name != "beta" {
		t.Fatalf("user rules = %+v", snap.UserRules)
	}
	if snap.Version == 0 {
		t.Fatal("snapshot version is zero")
	}
}

// TestOpenRequiresAgentDir guards the "never inside the repo" rule at the API
// boundary: without an agent directory there is nowhere legal to write.
func TestOpenRequiresAgentDir(t *testing.T) {
	if _, err := Open("  ", RepoIdentity{}); err == nil {
		t.Fatal("Open accepted an empty agent directory")
	}
}

// Instructions can be narrowed to one workflow or role, and clearing a scope
// takes those too.
func TestInstructionsByAudience(t *testing.T) {
	store, err := Open(t.TempDir(), RepoIdentity{ID: "audiencerepo0001"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for audience, text := range map[string]string{"": "all", AudienceWorkflow + "ops": "ops only", AudienceRole + "technician": "technicians"} {
		if err := store.SetInstructionsFor(ScopeUser, audience, text); err != nil {
			t.Fatal(err)
		}
	}
	all, err := store.AllInstructions(ScopeUser)
	if err != nil || len(all) != 3 || all[""] != "all" || all["workflow:ops"] != "ops only" || all["role:technician"] != "technicians" {
		t.Fatalf("instructions = %v, %v", all, err)
	}
	if repo, err := store.AllInstructions(ScopeRepo); err != nil || len(repo) != 0 {
		t.Fatalf("repo instructions = %v, %v", repo, err)
	}
	if err := store.SetInstructionsFor(ScopeUser, "bad#audience", "x"); err == nil {
		t.Fatal("an audience with the separator was stored")
	}
	if err := store.Clear(ScopeUser); err != nil {
		t.Fatal(err)
	}
	if all, err := store.AllInstructions(ScopeUser); err != nil || len(all) != 0 {
		t.Fatalf("after clear = %v, %v", all, err)
	}
}

func TestRepoTrustIsAskedOnce(t *testing.T) {
	store, err := Open(t.TempDir(), RepoIdentity{ID: "trustrepo0000001"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	if trusted, decided, err := store.RepoTrust(); err != nil || trusted || decided {
		t.Fatalf("before = %v %v %v", trusted, decided, err)
	}
	if err := store.SetRepoTrust(false); err != nil {
		t.Fatal(err)
	}
	if trusted, decided, err := store.RepoTrust(); err != nil || trusted || !decided {
		t.Fatalf("after no = %v %v %v", trusted, decided, err)
	}
	if err := store.SetRepoTrust(true); err != nil {
		t.Fatal(err)
	}
	if trusted, _, err := store.RepoTrust(); err != nil || !trusted {
		t.Fatalf("after yes = %v %v", trusted, err)
	}
}

// The snapshot is kept while the file is as it was; a write by another
// process, here another handle on the same file, is seen at once.
func TestSnapshotSeesWritesOfOtherProcesses(t *testing.T) {
	dir := t.TempDir()
	repo := RepoIdentity{ID: "snapshotrepo0001"}
	a, err := Open(dir, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	b, err := Open(dir, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	if err := a.SetRule(ScopeRepo, Rule{Name: "one", Content: "1"}); err != nil {
		t.Fatal(err)
	}
	first, err := a.Snapshot()
	if err != nil || len(first.RepoRules) != 1 {
		t.Fatalf("first = %+v, %v", first.RepoRules, err)
	}
	if again, err := a.Snapshot(); err != nil || &again.RepoRules[0] != &first.RepoRules[0] {
		t.Fatalf("an unchanged file was read again: %v", err)
	}
	if err := b.SetRule(ScopeRepo, Rule{Name: "two", Content: "2"}); err != nil {
		t.Fatal(err)
	}
	if after, err := a.Snapshot(); err != nil || len(after.RepoRules) != 2 {
		t.Fatalf("after another handle wrote = %+v, %v", after.RepoRules, err)
	}
}
