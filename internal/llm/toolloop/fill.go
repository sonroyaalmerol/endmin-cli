package toolloop

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
)

// fillVariable starts the names of the variables that carry hidden values into
// a command.
const fillVariable = "ENDMIN_FILL_"

// hiddenNote tells a model how to use what it cannot see.
const hiddenNote = " Text such as {{secret:name}} stands for a value hidden from you. Copy it exactly as you see it, and the value is put in its place."

type gateKey struct{}

// withGate lets a tool that runs commands put hidden values into them.
func withGate(ctx context.Context, gate *modelio.Gate) context.Context {
	return context.WithValue(ctx, gateKey{}, gate)
}

// fillCommand is command with a variable for each placeholder in it, and the
// environment that holds them. The model's own text is what guards and
// questions to the user saw; the values are never part of the command.
func (w workspace) fillCommand(ctx context.Context, dialect shell.Dialect, command string) (string, []string, error) {
	gate, _ := ctx.Value(gateKey{}).(*modelio.Gate)
	if gate == nil || !mayHoldPlaceholder(command) {
		return command, w.env, nil
	}
	var filler *shell.Filler
	var values []string
	filled, err := gate.FromModel(modelio.Output{Text: command, Fill: func(at int, value string) (string, error) {
		if filler == nil {
			var err error
			if filler, err = shell.NewFiller(dialect, command); err != nil {
				return "", err
			}
		}
		n := slices.Index(values, value)
		if n < 0 {
			n = len(values)
			values = append(values, value)
		}
		return filler.Fill(at, fmt.Sprint(fillVariable, n), value)
	}})
	if err != nil || len(values) == 0 {
		return filled, w.env, err
	}
	env := w.env
	if env == nil {
		env = os.Environ()
	}
	env = slices.Clip(env)
	for n, value := range values {
		env = append(env, fmt.Sprint(fillVariable, n, "=", value))
	}
	return filled, env, nil
}

// mayHoldPlaceholder is a cheap first look. No character of a placeholder is
// escaped in JSON, so it works on raw arguments too.
func mayHoldPlaceholder(text string) bool { return strings.Contains(text, "{{") }

func quotePattern(_ int, value string) (string, error) { return regexp.QuoteMeta(value), nil }
