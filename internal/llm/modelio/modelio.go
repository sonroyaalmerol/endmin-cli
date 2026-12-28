// Package modelio is the one place where text passes between the harness and
// the models. Everything a model reads goes through a Gate, and so through
// every Middleware installed in it; the secret filter is one.
//
// A Gate is installed at the doors to a model, not where text is produced, so
// new code cannot bypass it by forgetting a call:
//
//   - llm.Client: every request to a model API
//   - agent.Runtime: an agent session's system prompt, prompts, steering and
//     the files it reads and writes through the host
//   - the host's tool bridge: every tool result, error and progress line
//   - agent.WorkerRequest: the prompts of worker processes
package modelio

import (
	"context"
	"errors"
	"slices"
)

// Input is one piece of text on its way to a model.
type Input struct {
	// Source says where the text comes from, in words for the user:
	// "read_file .env".
	Source string
	Text   string
	// Urgent says nobody can wait, as for a progress line, so a Middleware
	// must decide by itself at once.
	Urgent     bool
	ToolResult bool
}

// Middleware sees every Input and returns the text the model gets instead. It
// may block, for example on a question to the user, until ctx ends. Text that
// needs no change should be returned as it is, not as a copy: this runs on the
// whole conversation for every request.
type Middleware interface {
	ToModel(ctx context.Context, in Input) string
}

// Restorer is a Middleware that can undo its change in text a model wrote.
type Restorer interface {
	// FromModel returns out.Text with what ToModel replaced put back; an
	// error refuses the use of it.
	FromModel(out Output) (string, error)
}

// Output is text a model wrote, on its way to a file or a program here.
type Output struct {
	Text string
	// File is the file it goes to, for the user, and Current what that file
	// holds now. Both are empty for a program.
	File, Current string
	// Fill, when set, says how a value goes in at offset at of Text, such as
	// quoted for a shell; without it the value goes in as it is.
	Fill func(at int, value string) (string, error)
}

// Func adapts a function to Middleware.
type Func func(ctx context.Context, in Input) string

func (f Func) ToModel(ctx context.Context, in Input) string { return f(ctx, in) }

// Gate runs text through its middleware in order. A nil Gate changes nothing.
type Gate struct{ stages []Middleware }

// NewGate is a gate with the given middleware, the first one first.
func NewGate(stages ...Middleware) *Gate {
	return &Gate{stages: slices.Clone(stages)}
}

// ToModel returns what the model may read of in.
func (g *Gate) ToModel(ctx context.Context, in Input) string {
	if g == nil || in.Text == "" {
		return in.Text
	}
	for _, stage := range g.stages {
		in.Text = stage.ToModel(ctx, in)
	}
	return in.Text
}

// Err is err with its message passed through ToModel. An error whose message
// stays the same stays the same error, so callers can still tell what it is.
func (g *Gate) Err(ctx context.Context, source string, err error) error {
	if g == nil || err == nil {
		return err
	}
	message := err.Error()
	if text := g.ToModel(ctx, Input{Source: source, Text: message, ToolResult: true}); text != message {
		return errors.New(text)
	}
	return err
}

// FromModel undoes what the middleware did, the last one first.
func (g *Gate) FromModel(out Output) (string, error) {
	if g == nil {
		return out.Text, nil
	}
	for _, stage := range slices.Backward(g.stages) {
		restorer, ok := stage.(Restorer)
		if !ok {
			continue
		}
		var err error
		if out.Text, err = restorer.FromModel(out); err != nil {
			return "", err
		}
	}
	return out.Text, nil
}
