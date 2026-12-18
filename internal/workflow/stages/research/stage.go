// Package research is the Research stage. It gathers evidence about the task before anything is designed or changed.
//
// A stage is a reusable building block: any workflow type can include it in
// its sequence. The package holds what the stage is, not how a workflow runs
// it, so it depends on nothing.
package research

import (
	_ "embed"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/prompt"
)

const (
	// Name identifies the stage in run state, handoff schemas and tools.
	Name = "research"
	// Label is how the stage is shown to people.
	Label = "Research"
	// Artifact is the handoff file the stage writes in its output folder.
	Artifact = "research.md"
)

// contract is the stage contract the model reads when the stage starts.
//
//go:embed CONTEXT.md
var contract string

// Contract is the stage contract as a prompt source.
var Contract = prompt.New("stages/research/CONTEXT.md", contract)
