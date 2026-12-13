package tui

import (
	"slices"
	"testing"
)

func TestFuzzyScoreMatches(t *testing.T) {
	if _, ok := fuzzyScore("par", "internal/parser/file.go"); !ok {
		t.Fatal("expected a subsequence match")
	}
	if _, ok := fuzzyScore("par", "internal/path/runner.go"); !ok {
		t.Fatal("expected an in-order subsequence match")
	}
	if _, ok := fuzzyScore("par", "internal/persist/file.go"); ok {
		t.Fatal("expected no match when a letter is missing")
	}
	if _, ok := fuzzyScore("ba", "abc"); ok {
		t.Fatal("expected no match when the order is wrong")
	}
	if _, ok := fuzzyScore("", "anything"); !ok {
		t.Fatal("expected an empty query to match")
	}
}

func TestFuzzyScoreOrdering(t *testing.T) {
	candidates := []string{"xxab", "xa-b", "abx", "zzz"}
	ranked := rankMatches("ab", candidates, 0)
	want := []string{"abx", "xa-b", "xxab"}
	if !slices.Equal(ranked, want) {
		t.Fatalf("rankMatches = %v, want %v", ranked, want)
	}
	if len(rankMatches("ab", candidates, 2)) != 2 {
		t.Fatal("expected the limit to cap the matches")
	}
}

func TestRankMatchesFilters(t *testing.T) {
	ranked := rankMatches("mod", []string{"/model", "/hotkeys", "/thinking"}, 8)
	if !slices.Equal(ranked, []string{"/model"}) {
		t.Fatalf("rankMatches = %v, want [/model]", ranked)
	}
}
