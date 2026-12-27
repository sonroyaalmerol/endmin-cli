package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/cold"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func openStore(t *testing.T) (*Store, string) {
	t.Helper()
	agentDir := t.TempDir()
	repo, err := ResolveRepoID(t.Context(), t.TempDir())
	if err != nil {
		t.Fatalf("resolve repo: %v", err)
	}
	store, err := Open(t.Context(), agentDir, repo)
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

func TestStoreWritesOnlyUnderItsStorageDirectory(t *testing.T) {
	store, agentDir := openStore(t)
	if err := store.SetTopic(ScopeRepo, Topic{Slug: "topic", Content: "note"}); err != nil {
		t.Fatalf("set topic: %v", err)
	}
	for _, file := range listFiles(t, agentDir) {
		if !strings.HasPrefix(filepath.ToSlash(file), "storage/") {
			t.Errorf("unexpected file %q in the agent directory, all memory belongs under storage", file)
		}
	}
	info, err := os.Stat(store.Path())
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
}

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
	if err := store.SetTopic(ScopeUser, Topic{Slug: "t00", Content: "updated"}); err != nil {
		t.Fatalf("replace topic at the cap: %v", err)
	}
}

func TestOneTopicIsReadAndWrittenWithoutLoadingTheOthers(t *testing.T) {
	store, _ := openStore(t)
	for _, slug := range []string{"wanted", "unloadable"} {
		if err := store.SetTopic(ScopeRepo, Topic{Slug: slug, Content: "note"}); err != nil {
			t.Fatalf("set topic %s: %v", slug, err)
		}
	}
	if err := store.update(func(tx *sql.Tx) error {
		return store.exec(tx, `UPDATE memory_topics SET updated_at = 'never' WHERE slug = 'unloadable'`)
	}); err != nil {
		t.Fatalf("damage the other topic: %v", err)
	}
	if topic, found, err := store.Topic(ScopeRepo, "wanted"); err != nil || !found || topic.Content != "note" {
		t.Errorf("topic = %q, %v, %v; want it read by its key alone", topic.Content, found, err)
	}
	if err := store.SetTopic(ScopeRepo, Topic{Slug: "wanted", Content: "updated"}); err != nil {
		t.Errorf("set topic = %v, want the cap counted without loading topics", err)
	}
	if _, found, err := store.Topic(ScopeRepo, "absent"); err != nil || found {
		t.Errorf("absent topic found = %v, %v; want it reported missing without an error", found, err)
	}
}

func TestOpenRejectsANilContext(t *testing.T) {
	var missing context.Context
	if store, err := Open(missing, t.TempDir(), RepoIdentity{}); err == nil {
		t.Errorf("open = %v, nil; want an error for a nil context", store)
	}
}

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
	reopened, err := Open(t.Context(), agentDir, store.Repo())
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

func TestOpenRequiresAgentDir(t *testing.T) {
	if _, err := Open(t.Context(), "  ", RepoIdentity{}); err == nil {
		t.Fatal("Open accepted an empty agent directory")
	}
}

func TestInstructionsByAudience(t *testing.T) {
	store, err := Open(t.Context(), t.TempDir(), RepoIdentity{ID: "audiencerepo0001"})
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
	store, err := Open(t.Context(), t.TempDir(), RepoIdentity{ID: "trustrepo0000001"})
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

func TestSnapshotSeesWritesOfOtherProcesses(t *testing.T) {
	dir := t.TempDir()
	repo := RepoIdentity{ID: "snapshotrepo0001"}
	a, err := Open(t.Context(), dir, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	b, err := Open(t.Context(), dir, repo)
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

func TestATopicIsAnArtifactUntilItIsDeleted(t *testing.T) {
	store, _ := openStore(t)
	uri := topicURI(userKey, "deploys")
	if err := store.SetTopic(ScopeUser, Topic{Slug: "deploys", Content: "Argo CD"}); err != nil {
		t.Fatal(err)
	}
	document, err := store.engine.Artifacts.Read(t.Context(), uri, 0)
	if err != nil || string(document.Content) != "Argo CD" {
		t.Fatalf("artifact = %q, %v; want the topic content", document.Content, err)
	}
	if err := store.DeleteTopic(ScopeUser, "deploys"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.engine.Artifacts.Read(t.Context(), uri, 0); !errors.Is(err, artifact.ErrNotFound) {
		t.Fatalf("after delete err = %v, want ErrNotFound", err)
	}
}

func TestSnapshotFollowsTheRepository(t *testing.T) {
	store, _ := openStore(t)
	if err := store.SetRule(ScopeRepo, Rule{Name: "one", Content: "1"}); err != nil {
		t.Fatal(err)
	}
	first, err := store.Snapshot()
	if err != nil || len(first.RepoRules) != 1 {
		t.Fatalf("first = %+v, %v", first.RepoRules, err)
	}
	store.SetRepo(RepoIdentity{ID: "another"})
	if other, err := store.Snapshot(); err != nil || len(other.RepoRules) != 0 {
		t.Fatalf("another repository sees %+v, %v; want no rules", other.RepoRules, err)
	}
}

func storeWithAnIndexedArtifact(t *testing.T) *Store {
	t.Helper()
	store, _ := openStore(t)
	embedder, err := cold.NewOpenAIEmbedder(cold.OpenAIConfig{BaseURL: testkit.EmbeddingServer(t).URL, Model: "small"})
	if err != nil {
		t.Fatal(err)
	}
	store.SetEmbedder(embedder)
	uri := artifact.URI{Scope: "repo", RunID: "run1", Stage: "plan", Name: "plan"}
	if _, err := store.Artifacts().Commit(t.Context(), artifact.Change{URI: uri, Content: []byte("backoff with jitter")}); err != nil {
		t.Fatal(err)
	}
	if err := store.Recall().Index(t.Context(), []string{uri.String()}, []string{"backoff with jitter"}); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestRecallFindsByVectorOnceAnEmbedderIsSet(t *testing.T) {
	store := storeWithAnIndexedArtifact(t)
	hits, err := store.Recall().Search(t.Context(), "zebra", 5)
	if err != nil || len(hits) != 1 {
		t.Fatalf("hits = %v, %v, want the indexed artifact although it shares no word with the query", hits, err)
	}
}

func TestRecallMatchesNoOtherWordOnceTheEmbedderIsRemoved(t *testing.T) {
	store := storeWithAnIndexedArtifact(t)
	if hits, err := store.Recall().Search(t.Context(), "zebra", 5); err != nil || len(hits) != 1 {
		t.Fatalf("hits before removal = %v, %v, want the indexed artifact, found by vector alone", hits, err)
	}
	store.SetEmbedder(nil)
	hits, err := store.Recall().Search(t.Context(), "zebra", 5)
	if err != nil || len(hits) != 0 {
		t.Fatalf("hits = %v, %v, want none, as no word matches and there is no embedder", hits, err)
	}
}

func TestANilStoreOffersNoRecall(t *testing.T) {
	var store *Store
	if got := store.Recall(); got != nil {
		t.Fatalf("recall = %v, want none without a store", got)
	}
}
