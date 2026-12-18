package classifier_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

var errNoGood = errors.New("keeps the word bad")

func noBad(_, rewritten string) error {
	if strings.Contains(rewritten, "bad") {
		return errNoGood
	}
	return nil
}

func TestRewriteKeepsOnlyCheckedRewritesAndAsksAgainOnce(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	replies := []string{
		`{"passages":[{"id":1,"text":"good one"},{"id":2,"text":"still bad"}]}`,
		`{"passages":[{"id":2,"text":"good two"}]}`,
	}
	var calls []spec.CompleteRequest
	models.CompleteFn = func(_ context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
		calls = append(calls, req)
		return scopeTextReply(replies[len(calls)-1]), nil
	}
	cfg := spec.ModelConfig{Roles: map[spec.Role][]string{spec.Reviewer: {"zai/reviewer"}}}
	out, err := classifier.NewScopeChecker(cfg, models).Rewrite(t.Context(), prompt.Content("rules"),
		[]classifier.Passage{{Text: "bad one", Notes: "- bad"}, {Text: "bad two", Notes: "- bad"}}, noBad, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(out, []string{"good one", "good two"}) {
		t.Fatalf("out = %q", out)
	}
	if len(calls) != 2 || calls[0].Model.ID != "reviewer" || !strings.Contains(calls[1].Messages[2].Content, "passage 2: keeps the word bad") {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestRewriteLeavesPassagesAsTheyWereWhenNothingPasses(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	calls := 0
	models.CompleteFn = func(context.Context, spec.CompleteRequest) (spec.CompleteResponse, error) {
		calls++
		return scopeTextReply(`not json`), nil
	}
	cfg := spec.ModelConfig{Roles: map[spec.Role][]string{spec.Reviewer: {"zai/reviewer"}}}
	out, err := classifier.NewScopeChecker(cfg, models).Rewrite(t.Context(), prompt.Content("rules"),
		[]classifier.Passage{{Text: "bad one"}}, noBad, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out[0] != "bad one" || calls != 3 {
		t.Fatalf("out = %q after %d calls", out, calls)
	}
}

func TestRewriteWithoutModelsChangesNothing(t *testing.T) {
	out, err := classifier.NewScopeChecker(spec.ModelConfig{}, nil).Rewrite(t.Context(), prompt.Content("rules"),
		[]classifier.Passage{{Text: "bad one"}}, noBad, nil)
	if !errors.Is(err, classifier.ErrNoClassifier) || out[0] != "bad one" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
}
