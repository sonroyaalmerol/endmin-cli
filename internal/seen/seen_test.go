package seen_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/seen"
)

// upper is a translator of its own kind: the harness now writes OLD as NEW.
type upper struct{}

func (upper) Current(text, content string) (string, []string) {
	if !strings.Contains(text, "OLD") || strings.Contains(content, "OLD") {
		return text, nil
	}
	return strings.ReplaceAll(text, "OLD", "NEW"), []string{"OLD is NEW"}
}

func (upper) Hint(text string) string {
	if strings.Contains(text, "OLD") {
		return " try NEW"
	}
	return ""
}

func TestAnyToolCanUseTheLedgerOfItsConversation(t *testing.T) {
	ctx := seen.With(t.Context(), seen.New(upper{}))
	l := seen.From(ctx)
	// A tool tidied what the model wrote.
	l.Note("a.svg", "<svg>\r\n<path d=\"M0 0\"/>\r\n<g></g>\r\n</svg>\r\n")
	got, err := l.Edit("a.svg", "a.svg", "<svg>\n<path d=\"M0 0\"/>\n</svg>\n", "<path d=\"M0 0\"/>", "<path d=\"M1 1\"/>")
	if err != nil || got.Text != "<svg>\n<path d=\"M1 1\"/>\n</svg>\n" {
		t.Fatalf("%v\n%s", err, got.Text)
	}
	got, err = l.Edit("b", "b", "x NEW y\n", "x OLD", "z OLD")
	if err != nil || got.Text != "z NEW y\n" || !strings.Contains(got.Note, "OLD is NEW") {
		t.Fatalf("%v, %+v", err, got)
	}
	if l.Hint("where is OLD") != " try NEW" {
		t.Error("no hint")
	}
}

func TestOneConversationKnowsNothingOfAnother(t *testing.T) {
	a, b := seen.New(), seen.New()
	a.Note("f", "one\ntwo\n")
	if _, err := b.Edit("f", "f", "ONE\ntwo\n", "one\ntwo", "one\n2"); !errors.Is(err, seen.ErrUnknown) {
		t.Fatalf("err = %v", err)
	}
	if got, err := a.Edit("f", "f", "ONE\ntwo\n", "one\ntwo", "one\n2"); err != nil || got.Text != "ONE\n2\n" {
		t.Fatalf("%v, %q", err, got.Text)
	}
	// No ledger, as in a tool called from elsewhere, is no reason to fail.
	none := seen.From(t.Context())
	none.Note("f", "x")
	if got, err := none.Write("f", "f", "a", "b"); err != nil || got.Text != "b" {
		t.Fatalf("%v, %q", err, got.Text)
	}
}
