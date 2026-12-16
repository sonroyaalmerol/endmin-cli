// Package access says which tools each stage of a workflow may use. A
// workflow type writes it down once, as a Table; the tools a stage offers and
// the check every call passes both come from that table, so the two cannot
// disagree, and no tool can be allowed in two places.
package access

import (
	"context"
	"fmt"
	"slices"
)

// Stages is a set of stages, by their number.
type Stages uint64

// In is the set of the given stages.
func In(stages ...int) Stages {
	var s Stages
	for _, stage := range stages {
		s |= 1 << stage
	}
	return s
}

// Every stage there can be.
const Every = ^Stages(0)

// Has says whether the set has the stage.
func (s Stages) Has(stage int) bool { return stage >= 0 && stage < 64 && s&(1<<stage) != 0 }

// Call is a call of a tool in a stage.
type Call struct {
	Stage int
	Tool  string
	Input map[string]any
}

// Check looks at a call a rule allows by its stage, with what the workflow
// knows, E. It returns why the call is refused, if it is, and the input to run
// it with instead, if that changes.
type Check[E any] func(ctx context.Context, env E, call Call) (refused string, input map[string]any)

// Rule is where some tools may be used.
type Rule[E any] struct {
	Tools []string
	In    Stages
	Check Check[E]
	// Elsewhere is why a stage the rule does not have refuses the tools;
	// empty for the workflow's own words.
	Elsewhere string
	// Changes says whether a call changes something, rather than only looks;
	// nil for never.
	Changes func(input map[string]any) bool
	// Leaves are the stages in which a call that changes something may leave
	// the files it changed so; in the others the harness puts them back.
	Leaves Stages
}

// Always is Changes for tools that change something whatever they are asked.
func Always(map[string]any) bool { return true }

// Table is the rules of a workflow.
type Table[E any] struct {
	rules     map[string]Rule[E]
	order     []string
	otherwise Rule[E]
}

// New is a table of rules, and of otherwise for the tools they do not name.
// A tool in two rules is a mistake that it refuses.
func New[E any](otherwise Rule[E], rules ...Rule[E]) (*Table[E], error) {
	t := &Table[E]{rules: map[string]Rule[E]{}, otherwise: otherwise}
	for _, rule := range rules {
		for _, tool := range rule.Tools {
			if _, twice := t.rules[tool]; twice {
				return nil, fmt.Errorf("access: %s has two rules", tool)
			}
			t.rules[tool] = rule
			t.order = append(t.order, tool)
		}
	}
	return t, nil
}

// Must is New for tables written in the code.
func Must[E any](otherwise Rule[E], rules ...Rule[E]) *Table[E] {
	t, err := New(otherwise, rules...)
	if err != nil {
		panic(err)
	}
	return t
}

// Offers is the tools a stage may use that the table names, in its order.
func (t *Table[E]) Offers(stage int) []string {
	var out []string
	for _, tool := range t.order {
		if t.rules[tool].In.Has(stage) {
			out = append(out, tool)
		}
	}
	return out
}

// Named says whether a rule of its own names the tool.
func (t *Table[E]) Named(tool string) bool {
	_, ok := t.rules[tool]
	return ok
}

// Decision is what the table says of a call.
type Decision struct {
	// Allowed by the stage. Refused is why the call may not run: the rule's
	// Elsewhere, or what its check said.
	Allowed bool
	Refused string
	// Input is what to run the call with, when the check changed it.
	Input map[string]any
}

// OK says whether the call may run.
func (d Decision) OK() bool { return d.Allowed && d.Refused == "" }

// Decide says whether a call may run.
func (t *Table[E]) Decide(ctx context.Context, env E, call Call) Decision {
	rule, ok := t.rules[call.Tool]
	if !ok {
		rule = t.otherwise
	}
	if !rule.In.Has(call.Stage) {
		return Decision{Refused: rule.Elsewhere}
	}
	d := Decision{Allowed: true}
	if rule.Check != nil {
		d.Refused, d.Input = rule.Check(ctx, env, call)
	}
	return d
}

// Changes says whether a call changes something.
func (t *Table[E]) Changes(call Call) bool {
	rule, ok := t.rules[call.Tool]
	if !ok {
		rule = t.otherwise
	}
	return rule.Changes != nil && rule.Changes(call.Input)
}

// Leaves says whether a call may leave the files it changed changed.
func (t *Table[E]) Leaves(call Call) bool {
	rule, ok := t.rules[call.Tool]
	if !ok {
		rule = t.otherwise
	}
	return rule.Changes == nil || rule.Leaves.Has(call.Stage)
}

// Stages are where a tool may be used.
func (t *Table[E]) Stages(tool string) Stages {
	if rule, ok := t.rules[tool]; ok {
		return rule.In
	}
	return t.otherwise.In
}

// Tools are every tool the table names.
func (t *Table[E]) Tools() []string { return slices.Clone(t.order) }
