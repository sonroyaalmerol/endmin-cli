package memory

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkTopicLookup(b *testing.B) {
	store, err := Open(b.Context(), b.TempDir(), RepoIdentity{ID: "benchrepo0000001"})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := store.Close(); err != nil {
			b.Error(err)
		}
	})
	for i := range MaxTopics {
		if err := store.SetTopic(ScopeRepo, Topic{Slug: fmt.Sprintf("topic-%d", i), Content: strings.Repeat("x", MaxTopicBytes)}); err != nil {
			b.Fatal(err)
		}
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
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := store.Close(); err != nil {
			b.Error(err)
		}
	})
	for i := range 16 {
		if err := store.SetRule(ScopeRepo, Rule{Name: fmt.Sprintf("rule-%d", i), Content: "be careful"}); err != nil {
			b.Fatal(err)
		}
		if err := store.SetTopic(ScopeRepo, Topic{Slug: fmt.Sprintf("topic-%d", i), Content: "note"}); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := store.Snapshot(); err != nil {
			b.Fatal(err)
		}
	}
}
