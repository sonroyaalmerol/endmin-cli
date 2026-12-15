package memory

import (
	"fmt"
	"strings"
	"testing"
)

// TestRenderEmptyStoreIsEmpty keeps every caller simple: nothing to inject means
// no block at all, not an empty tag.
func TestRenderEmptyStoreIsEmpty(t *testing.T) {
	if got := Render(Snapshot{}, nil, ModeMain); got != "" {
		t.Fatalf("Render on an empty snapshot = %q, want empty", got)
	}
	var nilStore *Store
	if block, version := nilStore.RenderFor(nil, ModeMain); block != "" || version != 0 {
		t.Fatalf("nil store rendered %q at version %d", block, version)
	}
}

// TestRenderOrderAndDeterminism pins the layout the prompt relies on: the same
// input must produce byte-identical output, twice.
func TestRenderOrderAndDeterminism(t *testing.T) {
	snap := Snapshot{
		UserInstructions: "keep diffs small",
		RepoInstructions: "run go test ./...",
		UserRules:        []Rule{{Name: "user-rule", Content: "user content"}},
		RepoRules:        []Rule{{Name: "zeta", Globs: []string{"internal/**"}, Content: "zeta content"}},
		RepoIndex:        []IndexEntry{{Slug: "alpha", Title: "Alpha", Hook: "first"}},
	}
	first := Render(snap, []string{"internal/memory/render.go"}, ModeMain)
	second := Render(snap, []string{"internal/memory/render.go"}, ModeMain)
	if first != second {
		t.Fatalf("render is not deterministic:\n%s\n---\n%s", first, second)
	}
	for _, want := range []string{blockOpen, blockClose, "### User instructions", "### Repo instructions", "- [repo] zeta", "- alpha"} {
		if !strings.Contains(first, want) {
			t.Fatalf("rendered block is missing %q:\n%s", want, first)
		}
	}
	if !strings.Contains(first, "- [user] user-rule: user content") {
		t.Fatalf("a rule without globs must always apply:\n%s", first)
	}
}

// TestRenderHardCaps feeds maximum-size input and asserts the documented byte
// ceilings, which is what keeps one injection from crowding out the prompt.
func TestRenderHardCaps(t *testing.T) {
	big := Snapshot{
		UserInstructions: strings.Repeat("u", MaxInstructionsBytes),
		RepoInstructions: strings.Repeat("r", MaxInstructionsBytes),
		UserRules:        manyRules(ScopeUser),
		RepoRules:        manyRules(ScopeRepo),
		UserIndex:        manyIndex(),
		RepoIndex:        manyIndex(),
	}
	for _, tc := range []struct {
		mode string
		cap  int
	}{
		{ModeMain, BudgetMain},
		{ModeWorker, BudgetWorker},
	} {
		block := Render(big, []string{"src/app.go"}, tc.mode)
		if len(block) > tc.cap {
			t.Fatalf("%s block is %d bytes, over the %d byte cap", tc.mode, len(block), tc.cap)
		}
		if !strings.HasSuffix(block, blockClose+"\n") {
			t.Fatalf("%s block does not close cleanly: ...%q", tc.mode, block[len(block)-40:])
		}
		if strings.Count(block, blockOpen) != 1 || strings.Count(block, blockClose) != 1 {
			t.Fatalf("%s block has unbalanced tags", tc.mode)
		}
	}
	// The worker slice is the smaller one by construction.
	if worker, main := len(Render(big, nil, ModeWorker)), len(Render(big, nil, ModeMain)); worker >= main {
		t.Fatalf("worker block = %d bytes, main = %d bytes", worker, main)
	}
}

// TestRenderWorkerOmitsUserScope enforces the worker contract: a worker sees the
// curated repository memory, never the user-level preferences.
func TestRenderWorkerOmitsUserScope(t *testing.T) {
	snap := Snapshot{
		UserInstructions: "user secret",
		RepoInstructions: "repo rule",
		UserIndex:        []IndexEntry{{Slug: "user-topic"}},
		RepoIndex:        []IndexEntry{{Slug: "repo-topic"}},
	}
	block := Render(snap, nil, ModeWorker)
	if strings.Contains(block, "user secret") || strings.Contains(block, "user-topic") {
		t.Fatalf("worker block leaked user scope:\n%s", block)
	}
	if !strings.Contains(block, "repo rule") || !strings.Contains(block, "repo-topic") {
		t.Fatalf("worker block is missing repo scope:\n%s", block)
	}
	if mainBlock := Render(snap, nil, ModeMain); !strings.Contains(mainBlock, "user-topic") {
		t.Fatalf("main block is missing the user index:\n%s", mainBlock)
	}
}

func manyRules(scope string) []Rule {
	out := make([]Rule, 0, MaxRules)
	for i := range MaxRules {
		out = append(out, Rule{
			Name:    fmt.Sprintf("%s-%02d", scope, i),
			Globs:   []string{"src/**"},
			Content: strings.Repeat("c", 400),
		})
	}
	return out
}

func manyIndex() []IndexEntry {
	out := make([]IndexEntry, 0, MaxTopics)
	for i := range MaxTopics {
		out = append(out, IndexEntry{Slug: fmt.Sprintf("topic-%02d", i), Title: strings.Repeat("t", 90), Hook: strings.Repeat("h", 120)})
	}
	return out
}

// TestMatchRules covers the glob semantics a repo rule depends on.
func TestMatchRules(t *testing.T) {
	rules := []Rule{
		{Name: "always", Content: "no globs"},
		{Name: "go-tests", Globs: []string{"**/*_test.go"}},
		{Name: "memory-pkg", Globs: []string{"internal/memory/**"}},
		{Name: "root-file", Globs: []string{"go.mod"}},
		{Name: "unrelated", Globs: []string{"docs/*.md"}},
	}
	cases := []struct {
		name  string
		paths []string
		want  []string
	}{
		{"no paths keeps only the unconditional rule", nil, []string{"always"}},
		{"nested test file", []string{"internal/memory/store_test.go"}, []string{"always", "go-tests", "memory-pkg"}},
		{"double star matches zero directories", []string{"main_test.go"}, []string{"always", "go-tests"}},
		{"exact file", []string{"./go.mod"}, []string{"always", "root-file"}},
		{"single star is one segment", []string{"docs/readme.md"}, []string{"always", "unrelated"}},
		{"single star does not cross segments", []string{"docs/deep/readme.md"}, []string{"always"}},
		{"unrelated path", []string{"cmd/endmin-cli/main.go"}, []string{"always"}},
	}
	for _, tc := range cases {
		got := MatchRules(rules, tc.paths)
		names := make([]string, 0, len(got))
		for _, rule := range got {
			names = append(names, rule.Name)
		}
		if strings.Join(names, ",") != strings.Join(tc.want, ",") {
			t.Fatalf("%s: matched %v, want %v", tc.name, names, tc.want)
		}
	}
}

// TestMatchGlobEdges covers the recursion and normalization edges directly.
func TestMatchGlobEdges(t *testing.T) {
	cases := []struct {
		pattern string
		name    string
		want    bool
	}{
		{"**", "a/b/c.go", true},
		{"a/**/z", "a/z", true},
		{"a/**/z", "a/b/c/z", true},
		{"a/**/z", "a/b/c/y", false},
		{"internal", "internal/base/db.go", true},
		{"internal/*", "internal/base/db.go", true},
		{"internal/", "internal/base/db.go", true},
		{"*.go", "main.go", true},
		{"*.go", "internal/main.go", false},
		{"", "main.go", false},
		{"main.go", "", false},
		{"[", "main.go", false},
	}
	for _, tc := range cases {
		if got := MatchGlob(tc.pattern, tc.name); got != tc.want {
			t.Fatalf("MatchGlob(%q, %q) = %v, want %v", tc.pattern, tc.name, got, tc.want)
		}
	}
}

// TestTrimSectionsKeepsWholeLines guards the truncation helper used when even the
// section budgets together exceed the block budget.
func TestTrimSectionsKeepsWholeLines(t *testing.T) {
	text := "## Instructions\nhello\n## Rules\nworld\n"
	trimmed := trimSections(text, len(text)-3)
	if strings.HasSuffix(trimmed, "##") || !strings.HasSuffix(trimmed, "\n") {
		t.Fatalf("trimmed text = %q", trimmed)
	}
	if trimSections(text, 0) != "" {
		t.Fatal("trimSections with a zero limit returned text")
	}
}
