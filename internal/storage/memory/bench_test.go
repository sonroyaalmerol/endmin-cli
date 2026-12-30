package memory

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func BenchmarkTopicLookup(b *testing.B) {
	store, err := Open(b.Context(), b.TempDir(), RepoIdentity{ID: "benchrepo0000001"})
	must.OK(b, err)
	b.Cleanup(func() {
		if err := store.Close(); err != nil {
			b.Error(err)
		}
	})
	for i := range MaxTopics {
		must.OK(b, store.SetTopic(ScopeRepo, Topic{Slug: fmt.Sprintf("topic-%d", i), Content: strings.Repeat("x", MaxTopicBytes)}))
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := store.Topic(ScopeRepo, "topic-7"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSnapshotUnchanged(b *testing.B) {
	store, err := Open(b.Context(), b.TempDir(), RepoIdentity{ID: "benchrepo0000001"})
	must.OK(b, err)
	b.Cleanup(func() {
		if err := store.Close(); err != nil {
			b.Error(err)
		}
	})
	for i := range 16 {
		must.OK(b, store.SetRule(ScopeRepo, Rule{Name: fmt.Sprintf("rule-%d", i), Content: "be careful"}))
		must.OK(b, store.SetTopic(ScopeRepo, Topic{Slug: fmt.Sprintf("topic-%d", i), Content: "note"}))
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := store.Snapshot(); err != nil {
			b.Fatal(err)
		}
	}
}
