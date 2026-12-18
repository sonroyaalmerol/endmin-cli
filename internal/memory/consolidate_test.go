package memory

import (
	"context"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"strings"
	"testing"
	"time"
)

// fakeConsolidator records the request it saw and answers with a fixed plan.
type fakeConsolidator struct {
	plan  ConsolidatePlan
	err   error
	calls int
	seen  ConsolidateRequest
}

func (f *fakeConsolidator) Consolidate(_ context.Context, req ConsolidateRequest) (ConsolidatePlan, error) {
	f.calls++
	f.seen = req
	return f.plan, f.err
}

func seedJournal(t *testing.T, store *Store, runs int) {
	t.Helper()
	for i := range runs {
		obs := Observation{RunID: "run-abcde" + string(rune('0'+i)), Stage: "execute", Summary: "fixed the retry loop", Paths: []string{"internal/retry/retry.go"}}
		if err := store.AppendObservation(obs, true); err != nil {
			t.Fatalf("append observation: %v", err)
		}
	}
}

func TestConsolidateWritesTopicsAndClearsJournal(t *testing.T) {
	store, _ := openStore(t)
	if err := store.SetInstructions(ScopeRepo, "keep diffs small"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRule(ScopeRepo, Rule{Name: "retry", Globs: []string{"internal/retry/**"}, Content: "retries back off"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetTopic(ScopeRepo, Topic{Slug: "old-topic", Title: "Old", Content: "stale", Kind: TopicObserved}); err != nil {
		t.Fatal(err)
	}
	seedJournal(t, store, 3)

	client := &fakeConsolidator{plan: ConsolidatePlan{Topics: []Topic{
		{Slug: "retry-policy", Title: "Retry policy", Content: "# Retry\nBackoff is exponential."},
	}}}
	if err := store.Consolidate(context.Background(), "", client); err != nil {
		t.Fatalf("consolidate: %v", err)
	}
	if client.calls != 1 {
		t.Fatalf("consolidator calls = %d, want 1", client.calls)
	}
	if len(client.seen.Journal) != 3 || len(client.seen.Topics) != 1 {
		t.Fatalf("request = %+v, want 3 journal entries and 1 topic", client.seen)
	}
	topics, err := store.Topics(ScopeRepo)
	if err != nil {
		t.Fatal(err)
	}
	if len(topics) != 1 || topics[0].Slug != "retry-policy" {
		t.Fatalf("topics = %+v, want only the planned topic", topics)
	}
	index, err := store.Index(ScopeRepo)
	if err != nil {
		t.Fatal(err)
	}
	if len(index) != 1 || index[0].Slug != "retry-policy" {
		t.Fatalf("index = %+v, want the planned topic", index)
	}
	if entries, err := store.Observations(); err != nil || len(entries) != 0 {
		t.Fatalf("journal = %v, err = %v, want empty", entries, err)
	}
	meta, _, err := store.ReadMeta()
	if err != nil {
		t.Fatal(err)
	}
	if meta.RunsSinceConsolidate != 0 || meta.LastConsolidatedAt.IsZero() || !meta.LeaseUntil.IsZero() {
		t.Fatalf("meta = %+v, want a reset, stamped and unlocked record", meta)
	}
}

// TestConsolidateLeavesCuratedMemoryAlone is the invariant that makes a model
// pass safe: instructions and rules are never read back for rewriting.
func TestConsolidateLeavesCuratedMemoryAlone(t *testing.T) {
	store, _ := openStore(t)
	if err := store.SetInstructions(ScopeRepo, "keep diffs small"); err != nil {
		t.Fatal(err)
	}
	rule := Rule{Name: "retry", Globs: []string{"internal/retry/**"}, Content: "retries back off"}
	if err := store.SetRule(ScopeRepo, rule); err != nil {
		t.Fatal(err)
	}
	seedJournal(t, store, 2)
	client := &fakeConsolidator{plan: ConsolidatePlan{Topics: []Topic{{Slug: "t", Content: "c"}}}}
	if err := store.Consolidate(context.Background(), "", client); err != nil {
		t.Fatalf("consolidate: %v", err)
	}
	if got, err := store.Instructions(ScopeRepo); err != nil || got != "keep diffs small" {
		t.Fatalf("instructions = %q, err = %v", got, err)
	}
	rules, err := store.Rules(ScopeRepo)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 1 || rules[0].Name != "retry" || rules[0].Content != "retries back off" {
		t.Fatalf("rules = %+v, want the curated rule untouched", rules)
	}
	if len(client.seen.Topics) != 0 {
		// The request must not even carry the curated memory.
		t.Fatalf("request topics = %+v", client.seen.Topics)
	}
}

func TestAFailedConsolidationChangesNothing(t *testing.T) {
	for _, tt := range []struct {
		name   string
		client Consolidator
	}{
		{name: "no model"},
		{name: "error", client: &fakeConsolidator{err: errors.New("provider down")}},
		{name: "oversized topic", client: &fakeConsolidator{plan: ConsolidatePlan{Topics: []Topic{
			{Slug: "huge", Content: strings.Repeat("x", MaxTopicBytes+1)},
		}}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store, _ := openStore(t)
			seedJournal(t, store, 3)
			if err := store.Consolidate(t.Context(), "", tt.client); err == nil {
				t.Fatal("the failure was not reported")
			}
			if topics, err := store.Topics(ScopeRepo); err != nil || len(topics) != 0 {
				t.Fatalf("topics = %+v, %v", topics, err)
			}
			if entries, err := store.Observations(); err != nil || len(entries) != 3 {
				t.Fatalf("the journal has %d entries, %v", len(entries), err)
			}
			// It is tried again, but not on every turn.
			if due, err := store.ConsolidationDue(time.Now()); err != nil || due {
				t.Fatalf("due at once: %v, %v", due, err)
			}
			if due, err := store.ConsolidationDue(time.Now().Add(2 * ConsolidateMinAge)); err != nil || !due {
				t.Fatalf("not due later: %v, %v", due, err)
			}
		})
	}
}

func TestConsolidateRespectsTheLease(t *testing.T) {
	store, _ := openStore(t)
	seedJournal(t, store, 2)
	if _, err := store.UpdateMeta(func(meta *RepoMeta) { meta.LeaseUntil = time.Now().Add(time.Minute) }); err != nil {
		t.Fatal(err)
	}
	client := &fakeConsolidator{plan: ConsolidatePlan{Topics: []Topic{{Slug: "t", Content: "c"}}}}
	if err := store.Consolidate(context.Background(), "", client); err != nil {
		t.Fatalf("consolidate under a live lease: %v", err)
	}
	if client.calls != 0 {
		t.Fatalf("consolidator calls = %d, want 0 while leased", client.calls)
	}
	if entries, err := store.Observations(); err != nil || len(entries) != 2 {
		t.Fatalf("journal = %v, err = %v, want it untouched", entries, err)
	}
}

func TestConsolidationDue(t *testing.T) {
	store, _ := openStore(t)
	now := time.Now()
	seedJournal(t, store, ConsolidateMinRuns)
	due, err := store.ConsolidationDue(now)
	if err != nil {
		t.Fatalf("due: %v", err)
	}
	if !due {
		t.Fatal("a repository with enough runs and no last pass is due")
	}
	if _, err := store.UpdateMeta(func(meta *RepoMeta) {
		meta.LastConsolidatedAt = now.Add(-time.Minute)
		meta.RunsSinceConsolidate = ConsolidateMinRuns
	}); err != nil {
		t.Fatal(err)
	}
	if due, err = store.ConsolidationDue(now); err != nil || due {
		t.Fatalf("due = %v, err = %v, want false inside the minimum age", due, err)
	}
	// A journal over the cap is due regardless of the run count.
	if err := store.SetJournal([]Observation{{Summary: strings.Repeat("y", MaxJournalBytes-64)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateMeta(func(meta *RepoMeta) { meta.RunsSinceConsolidate = 0 }); err != nil {
		t.Fatal(err)
	}
	if due, err = store.ConsolidationDue(now.Add(ConsolidateMinAge)); err != nil || !due {
		t.Fatalf("due = %v, err = %v, want true for an oversized journal", due, err)
	}
}

func TestConsolidateRejectsAnotherRepository(t *testing.T) {
	store, _ := openStore(t)
	if err := store.Consolidate(context.Background(), "someone-else", nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}

// fakeCompleter answers with a fixed reply per model key and records the calls.
type fakeCompleter struct {
	replies map[string]string
	errs    map[string]error
	models  []string
}

func (f *fakeCompleter) CompleteJSON(_ context.Context, model string, _ prompt.Text, _ string) (string, error) {
	f.models = append(f.models, model)
	if err := f.errs[model]; err != nil {
		return "", err
	}
	return f.replies[model], nil
}

func TestModelConsolidatorTriesTheChainInOrder(t *testing.T) {
	completer := &fakeCompleter{
		replies: map[string]string{
			"b/bad":  "no object here",
			"c/good": "```json\n" + `{"topics":[{"slug":"retry","title":"Retry","content":"backoff"}]}` + "\n```",
		},
		errs: map[string]error{"a/down": errors.New("provider down")},
	}
	c := NewModelConsolidator(completer, []string{"a/down", "b/bad", "c/good"})
	plan, err := c.Consolidate(context.Background(), ConsolidateRequest{RepoID: "r", Journal: []Observation{{Summary: "note"}}})
	if err != nil {
		t.Fatalf("consolidate: %v", err)
	}
	if len(plan.Topics) != 1 || plan.Topics[0].Slug != "retry" {
		t.Fatalf("plan = %+v", plan)
	}
	if want := []string{"a/down", "b/bad", "c/good"}; !equalStrings(completer.models, want) {
		t.Fatalf("models = %v, want %v", completer.models, want)
	}
}

func TestModelConsolidatorReportsTheLastFailure(t *testing.T) {
	completer := &fakeCompleter{errs: map[string]error{"a/down": errors.New("provider down")}}
	c := NewModelConsolidator(completer, []string{"a/down"})
	if _, err := c.Consolidate(context.Background(), ConsolidateRequest{}); err == nil {
		t.Fatal("want the provider error")
	}
	if _, err := NewModelConsolidator(completer, nil).Consolidate(context.Background(), ConsolidateRequest{}); err == nil {
		t.Fatal("want an error without a configured model")
	}
}

func TestParseConsolidateReplyRejectsUnusableReplies(t *testing.T) {
	for _, body := range []string{"", "no json", `{}`, `{"other":1}`} {
		if _, err := ParseConsolidateReply(body); err == nil {
			t.Fatalf("reply %q was accepted", body)
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestConsolidateLeavesTopicsWrittenOnPurpose(t *testing.T) {
	store, _ := openStore(t)
	if err := store.SetTopic(ScopeRepo, Topic{Slug: "deploys", Content: "Argo CD syncs main"}); err != nil {
		t.Fatal(err)
	}
	seedJournal(t, store, 1)
	plan := ConsolidatePlan{Topics: []Topic{{Slug: "deploys", Content: "overwritten"}}}
	for n := range 2 * MaxLearnedTopics {
		plan.Topics = append(plan.Topics, Topic{Slug: fmt.Sprintf("learned-%d", n), Content: "x"})
	}
	if err := store.Consolidate(t.Context(), "", &fakeConsolidator{plan: plan}); err != nil {
		t.Fatal(err)
	}
	if kept, _, err := store.Topic(ScopeRepo, "deploys"); err != nil || kept.Content != "Argo CD syncs main" {
		t.Fatalf("a topic written on purpose became %q, %v", kept.Content, err)
	}
	if topics, err := store.Topics(ScopeRepo); err != nil || len(topics) > MaxLearnedTopics+1 {
		t.Fatalf("%d topics, %v", len(topics), err)
	}
	// Nothing worth keeping is an answer too.
	if err := store.Consolidate(t.Context(), "", &fakeConsolidator{plan: ConsolidatePlan{Topics: []Topic{}}}); err != nil {
		t.Fatal(err)
	}
	if topics, err := store.Topics(ScopeRepo); err != nil || len(topics) != 1 {
		t.Fatalf("topics = %+v, %v", topics, err)
	}
}

func TestOpeningDropsTheOldDumpOfRunReports(t *testing.T) {
	dir := t.TempDir()
	repo := RepoIdentity{ID: "dump00000001"}
	store, err := Open(dir, repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetTopic(ScopeRepo, Topic{Slug: "recent-work", Kind: TopicObserved, Content: "Observations from finished runs:\n- research: - **N+1"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if store, err = Open(dir, repo); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	if index, err := store.Index(ScopeRepo); err != nil || len(index) != 0 {
		t.Fatalf("index = %+v, %v", index, err)
	}
}

func TestRulesAreShownByCategoryInAFixedOrder(t *testing.T) {
	store, _ := openStore(t)
	for _, rule := range []Rule{
		{Name: "zz", Content: "uncategorised"}, {Name: "deploy", Category: "decisions", Content: "Argo CD only"},
		{Name: "comments", Category: "code", Content: "few comments"}, {Name: "flat", Category: "design", Content: "flat, no gradients"},
	} {
		if err := store.SetRule(ScopeRepo, rule); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetRule(ScopeUser, Rule{Name: "x", Category: "misc", Content: "y"}); err == nil {
		t.Fatal("a category was made up")
	}
	rendered, _ := store.RenderFor(nil, ModeMain)
	block := rendered.String()
	at := -1
	for _, want := range []string{"### Code\n- [repo] comments", "### Design\n- [repo] flat", "### Decisions\n- [repo] deploy", "### Other\n- [repo] zz"} {
		next := strings.Index(block, want)
		if next <= at {
			t.Fatalf("%q is missing or out of order in:\n%s", want, block)
		}
		at = next
	}
}
