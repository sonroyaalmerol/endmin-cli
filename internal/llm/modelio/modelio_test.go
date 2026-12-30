package modelio

import (
	"context"
	"errors"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

type wrap struct{ open, close string }

func (w wrap) ToModel(_ context.Context, in Input) string { return w.open + in.Text + w.close }

func (w wrap) FromModel(out Output) (string, error) {
	text := out.Text
	if len(text) < 2 || text[:1] != w.open || text[len(text)-1:] != w.close {
		return "", errors.New("not mine: " + text)
	}
	return text[1 : len(text)-1], nil
}

func TestAGateRunsItsMiddlewareInOrderAndBack(t *testing.T) {
	gate := NewGate(wrap{"(", ")"}, Func(func(_ context.Context, in Input) string { return in.Text }), wrap{"[", "]"})
	must.Equal(t, gate.ToModel(t.Context(), Input{Text: "x"}), "[(x)]")
	if got, err := gate.FromModel(Output{Text: "[(x)]"}); err != nil || got != "x" {
		t.Fatalf("FromModel = %q, %v", got, err)
	}
	if _, err := gate.FromModel(Output{Text: "(x)"}); err == nil {
		t.Fatal("a refusal was dropped")
	}
}

func TestErrKeepsAnErrorThatDoesNotChange(t *testing.T) {
	cause := errors.New("x")
	same := NewGate(Func(func(_ context.Context, in Input) string { return in.Text }))
	if got := same.Err(t.Context(), "", cause); !errors.Is(got, cause) {
		t.Fatalf("Err = %v", got)
	}
	if got := NewGate(wrap{"(", ")"}).Err(t.Context(), "", cause); got.Error() != "(x)" {
		t.Fatalf("Err = %v", got)
	}
	var none *Gate
	if none.ToModel(t.Context(), Input{Text: "x"}) != "x" || none.Err(t.Context(), "", nil) != nil {
		t.Fatal("a nil gate changes text")
	}
}
