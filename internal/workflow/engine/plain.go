package engine

import (
	"context"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/working"
)

// Plain is Hooks that add nothing. A workflow embeds it and writes only the
// hooks it needs.
type Plain struct{}

var _ Hooks = Plain{}

func (Plain) CanStart(context.Context, int) error                      { return nil }
func (Plain) Opening(context.Context, spec.Marker)                     {}
func (Plain) Advice(spec.Marker) []string                              { return nil }
func (Plain) WorkingInput(context.Context, string) working.Input       { return working.Input{} }
func (Plain) Tree(context.Context, string) string                      { return "" }
func (Plain) Gate(context.Context, *Handoff) ([]spec.Violation, error) { return nil, nil }
func (Plain) Stored(context.Context, *Handoff)                         {}
func (Plain) Accepted(*Handoff)                                        {}
func (Plain) Sending(string)                                           {}
func (Plain) Escalates(int, workflow.State) bool                       { return false }
func (Plain) EscalatedText(workflow.State, string) string              { return "" }
func (Plain) Leaving(context.Context, spec.Marker, int, string) string { return "" }
func (Plain) RecoveryRecord(context.Context, string, workflow.State) string {
	return ""
}
func (Plain) Finishing(context.Context, spec.Marker, workflow.State, string) {}
func (Plain) Finished(*adapter.Finished)                                     {}
func (Plain) Returned(string, []string) error                                { return nil }
func (Plain) Reset()                                                         {}

func (Plain) Allow(context.Context, spec.Marker, workflow.State, workflow.Outcome) string {
	return ""
}

func (Plain) Check(context.Context, *Handoff, adapter.Update) (string, error) { return "", nil }

func (Plain) Verify(context.Context, *Handoff, adapter.Update) (string, error) { return "", nil }

func (Plain) Carry(context.Context, spec.Marker, workflow.State, workflow.Transition, string, *workflow.State) error {
	return nil
}

func (Plain) Restore(_ context.Context, _ string, saved workflow.State) (workflow.State, error) {
	return saved, nil
}
