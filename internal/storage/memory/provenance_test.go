package memory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sourceStore(t *testing.T) (*Store, string, string) {
	t.Helper()
	agentDir, root := t.TempDir(), t.TempDir()
	writeSource(t, root, "build.txt", "one")
	store := reopen(t, agentDir, root)
	return store, agentDir, root
}

func reopen(t *testing.T, agentDir, root string) *Store {
	t.Helper()
	repo, err := ResolveRepoID(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(t.Context(), agentDir, repo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func writeSource(t *testing.T, root, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func keepRule(t *testing.T, store *Store, basis string) {
	t.Helper()
	rule := Rule{Name: "build", Content: "make builds", Provenance: Provenance{Basis: basis, Sources: []string{"build.txt"}}}
	if err := store.SetRule(ScopeRepo, rule); err != nil {
		t.Fatal(err)
	}
}

func onlyRule(t *testing.T, store *Store) Rule {
	t.Helper()
	rules, err := store.Rules(ScopeRepo)
	if err != nil || len(rules) != 1 {
		t.Fatalf("rules = %+v, %v; want the one that was kept", rules, err)
	}
	return rules[0]
}

func TestAFactWhoseSourceIsUnchangedIsNotStaleAfterAReopen(t *testing.T) {
	store, agentDir, root := sourceStore(t)
	keepRule(t, store, "")
	got := onlyRule(t, reopen(t, agentDir, root))
	if got.Stale || got.Basis != BasisFactual || got.VerifiedRef == "" || got.VerifiedAt.IsZero() {
		t.Fatalf("provenance = %+v, want a verified fact that is not stale", got.Provenance)
	}
}

func TestAChangedSourceMarksAFactStaleEverywhereItIsShown(t *testing.T) {
	store, _, root := sourceStore(t)
	keepRule(t, store, BasisFactual)
	if err := store.SetTopic(ScopeRepo, Topic{Slug: "ops", Content: "make builds", Provenance: Provenance{Sources: []string{"build.txt"}}}); err != nil {
		t.Fatal(err)
	}
	if block, _ := store.RenderFor(nil, ModeMain); strings.Contains(block.String(), staleMark) {
		t.Fatalf("block = %s, want no stale mark before the source changes", block.String())
	}
	writeSource(t, root, "build.txt", "two")
	topic, _, err := store.Topic(ScopeRepo, "ops")
	if err != nil {
		t.Fatal(err)
	}
	block, _ := store.RenderFor(nil, ModeMain)
	if !onlyRule(t, store).Stale || !topic.Stale || strings.Count(block.String(), staleMark) != 2 {
		t.Fatalf("topic stale = %v, block = %s; want the rule and the topic marked stale", topic.Stale, block.String())
	}
}

func TestARemovedSourceMarksAFactStale(t *testing.T) {
	store, _, root := sourceStore(t)
	keepRule(t, store, BasisFactual)
	if err := os.Remove(filepath.Join(root, "build.txt")); err != nil {
		t.Fatal(err)
	}
	if !onlyRule(t, store).Stale {
		t.Fatal("rule is not stale, want stale because its source is gone")
	}
}

func TestAChangedSourceLeavesAPreferenceAlone(t *testing.T) {
	store, _, root := sourceStore(t)
	keepRule(t, store, BasisPreference)
	writeSource(t, root, "build.txt", "two")
	if onlyRule(t, store).Stale {
		t.Fatal("preference is stale, want only facts to need another look")
	}
}

func TestASourceOutsideTheRepositoryIsRefused(t *testing.T) {
	store, _, _ := sourceStore(t)
	err := store.SetRule(ScopeRepo, Rule{Name: "x", Content: "y", Provenance: Provenance{Basis: BasisPreference, Sources: []string{"../secret"}}})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid for a path that leaves the repository", err)
	}
}

func TestAFactWithAnUnreadableSourceIsRefused(t *testing.T) {
	store, _, _ := sourceStore(t)
	err := store.SetRule(ScopeRepo, Rule{Name: "x", Content: "y", Provenance: Provenance{Sources: []string{"missing.txt"}}})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid because nothing was verified", err)
	}
}

func TestProvenanceBeyondItsCapsIsRefused(t *testing.T) {
	for name, p := range map[string]Provenance{
		"sources":       {Sources: strings.Fields(strings.Repeat("a ", MaxSources+1))},
		"applicability": {Applicability: []string{strings.Repeat("a", MaxApplicabilityBytes+1)}},
	} {
		if _, err := normalizeProvenance(p); !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s: err = %v, want ErrTooLarge", name, err)
		}
	}
}

func TestAnUnknownBasisIsRefused(t *testing.T) {
	if _, err := normalizeProvenance(Provenance{Basis: "guess"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}

func TestAFactOfOneRepositoryIsNotSeenFromAnother(t *testing.T) {
	store, agentDir, _ := sourceStore(t)
	keepRule(t, store, BasisFactual)
	rules, err := reopen(t, agentDir, t.TempDir()).Rules(ScopeRepo)
	if err != nil || len(rules) != 0 {
		t.Fatalf("rules = %+v, %v; want none in another repository", rules, err)
	}
}
