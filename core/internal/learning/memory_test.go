package learning

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
)

func TestReminderDoesNotRegressAfterOlderSamples(t *testing.T) {
	m := &Memory{}
	rules := []ScopedRule{
		{Scope: memory.ScopeUser, Rule: memory.Rule{Name: "global", Content: "Current rule."}},
		{Scope: memory.ScopeUser, Rule: memory.Rule{Name: "scoped", Globs: []string{"*.go"}, Content: "Go rule."}},
	}
	paths := []string{"main.go"}
	if got := m.claimReminder(5, 2, rules, paths); len(got) != 2 {
		t.Fatalf("first sample = %v", got)
	}
	if got := m.claimReminder(4, 3, nil, nil); len(got) != 0 {
		t.Fatalf("older version sent %v", got)
	}
	if got := m.claimReminder(5, 3, rules, paths); len(got) != 1 || got[0].Rule.Content != "Go rule." {
		t.Fatalf("compaction with an older version should clear only path reminders, got %v", got)
	}
	m.claimReminder(6, 2, rules, paths)
	if got := m.claimReminder(6, 3, rules, paths); len(got) != 0 {
		t.Fatalf("older generation repeated %v", got)
	}
}

func TestEveryPathOfAListOfEditsFindsItsRules(t *testing.T) {
	got := memoryPaths(toolloop.EditFileToolName, json.RawMessage(`{"edits":[{"path":"a.go"},{"path":"b.md"}]}`))
	if want := []string{"a.go", "b.md"}; !slices.Equal(got, want) {
		t.Errorf("paths = %q, want %q so that a path rule fires for each edited file", got, want)
	}
}

type reminderHost struct {
	Host
	store *memory.Store
}

func (h reminderHost) MemoryStore() *memory.Store { return h.store }

func TestReminderOnlySendsApplicableRulesAfterCompactionOrChange(t *testing.T) {
	store, err := memory.Open(t.Context(), t.TempDir(), memory.RepoIdentity{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	set := func(name, content string, globs ...string) {
		t.Helper()
		if err := store.SetRule(memory.ScopeUser, memory.Rule{Name: name, Content: content, Globs: globs}); err != nil {
			t.Fatal(err)
		}
	}
	set("general", "Keep existing formatting.")
	set("tests", "Use table tests.", "**/*_test.go")
	set("docs", "Use sentence case.", "**/*.md")
	m := NewMemory(reminderHost{store: store})
	if m.block(nil, memory.ModeMain).Empty() {
		t.Fatal("missing initial memory")
	}
	args := json.RawMessage(`{"path":"main_test.go"}`)
	if first := m.reminder(0, "read_file", args); !strings.Contains(first, "Use table tests.") {
		t.Fatalf("initial reminder = %q", first)
	}
	after := m.reminder(1, "read_file", args)
	t.Logf("reminder after compaction = %d bytes", len(after))
	if !strings.Contains(after, "Use table tests.") || strings.Contains(after, "general") || memory.HasBlock(after) {
		t.Errorf("after compaction = %q", after)
	}
	if got := m.reminder(2, "read_file", json.RawMessage(`{"path":"main.go"}`)); got != "" {
		t.Errorf("unmatched path after compaction = %q", got)
	}
	m.reminder(2, "read_file", args)
	set("general", "Preserve existing formatting.")
	if delta := m.reminder(2, "read_file", args); !strings.Contains(delta, "Preserve existing formatting.") || strings.Contains(delta, "tests") || memory.HasBlock(delta) {
		t.Errorf("global change = %q", delta)
	}
	set("tests", "Use subtests.", "**/*_test.go")
	if got := m.reminder(2, "read_file", json.RawMessage(`{"path":"main.go"}`)); got != "" {
		t.Errorf("unrelated change = %q", got)
	}
	if got := m.reminder(2, "read_file", args); !strings.Contains(got, "Use subtests.") || strings.Contains(got, "general") {
		t.Errorf("deferred change = %q", got)
	}
	if got := m.reminder(2, "read_file", args); got != "" {
		t.Errorf("duplicate reminder = %q", got)
	}
}

func TestScopedOnlyMemoryReachesFirstMatchingRead(t *testing.T) {
	store, err := memory.Open(t.Context(), t.TempDir(), memory.RepoIdentity{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	m := NewMemory(reminderHost{store: store})
	if err := store.SetRule(memory.ScopeUser, memory.Rule{Name: "tests", Globs: []string{"**/*_test.go"}, Content: "Use subtests."}); err != nil {
		t.Fatal(err)
	}
	if !m.block(nil, memory.ModeMain).Empty() {
		t.Fatal("unexpected block before a path matches")
	}
	args := json.RawMessage(`{"path":"main_test.go"}`)
	if got := m.Reminder(nil, "read_file", args); !strings.Contains(got, "Use subtests.") {
		t.Fatalf("first matching read = %q", got)
	}
	if block := m.block([]string{"main_test.go"}, memory.ModeMain); !strings.Contains(block.String(), "Use subtests.") {
		t.Fatal("initial block lost the matching rule")
	}
	if got := m.Reminder(nil, "read_file", args); got != "" {
		t.Fatalf("repeated rule from the initial block: %q", got)
	}
}
