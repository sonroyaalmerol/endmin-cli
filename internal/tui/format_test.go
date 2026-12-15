package tui

import (
	"slices"
	"testing"
)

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
