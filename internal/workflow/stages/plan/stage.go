// Package plan is the Plan stage. It turns the design into concrete, ordered changes and checks.
//
// A stage is a reusable building block: any workflow type can include it in
// its sequence. The package holds what the stage is, not how a workflow runs
// it, so it depends on nothing.
package plan

import _ "embed"

const (
	// Name identifies the stage in run state, handoff schemas and tools.
	Name = "plan"
	// Label is how the stage is shown to people.
	Label = "Plan"
	// Artifact is the handoff file the stage writes in its output folder.
	Artifact = "plan.md"
)

// Contract is the stage contract the model reads when the stage starts.
//
//go:embed CONTEXT.md
var Contract string
