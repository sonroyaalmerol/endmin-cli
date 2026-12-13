package tui

import (
	"slices"
	"testing"
)

func TestFormatTokens(t *testing.T) {
	cases := []struct {
		in   int
		want string
	}{
		{0, "0"},
		{7, "7"},
		{999, "999"},
		{1000, "1k"},
		{1200, "1.2k"},
		{1234, "1.2k"},
		{9999, "10k"},
		{12000, "12k"},
		{123456, "123k"},
		{999999, "999k"},
		{1000000, "1M"},
		{1200000, "1.2M"},
		{12345678, "12.3M"},
	}
	for _, tc := range cases {
		if got := formatTokens(tc.in); got != tc.want {
			t.Fatalf("formatTokens(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestShortenHome(t *testing.T) {
	cases := []struct {
		path string
		home string
		want string
	}{
		{"/home/u", "/home/u", "~"},
		{"/home/u/code/x", "/home/u", "~/code/x"},
		{"/home/other/x", "/home/u", "/home/other/x"},
		{"relative/dir", "/home/u", "relative/dir"},
		{"/home/u", "", "/home/u"},
	}
	for _, tc := range cases {
		if got := shortenHome(tc.path, tc.home); got != tc.want {
			t.Fatalf("shortenHome(%q, %q) = %q, want %q", tc.path, tc.home, got, tc.want)
		}
	}
}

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
