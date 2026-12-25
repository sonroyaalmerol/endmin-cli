package toolloop

import (
	"context"
	"regexp"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
)

// hiddenNote tells a model how to use what it cannot see.
const hiddenNote = " Text such as {{secret:name}} stands for a value hidden from you. Copy it exactly as you see it, and the value is put in its place."

type gateKey struct{}

// withGate lets a tool that runs commands put hidden values into them.
func withGate(ctx context.Context, gate *modelio.Gate) context.Context {
	return context.WithValue(ctx, gateKey{}, gate)
}

// mayHoldPlaceholder is a cheap first look. No character of a placeholder is
// escaped in JSON, so it works on raw arguments too.
func mayHoldPlaceholder(text string) bool { return strings.Contains(text, "{{") }

func quotePattern(_ int, value string) (string, error) { return regexp.QuoteMeta(value), nil }
