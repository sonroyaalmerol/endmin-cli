// Package execute is the Execute stage. It makes the change, reviews it and verifies it.
//
// A stage is a reusable building block: any workflow type can include it in
// its sequence. The package holds what the stage is, not how a workflow runs
// it, so it depends on nothing.
package execute

import (
	_ "embed"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	// Name identifies the stage in run state, handoff schemas and tools.
	Name = "execute"
	// Label is how the stage is shown to people.
	Label = "Execute"
	// Artifact is the handoff file the stage writes in its output folder.
	Artifact = "execution.md"
)

// contract is the stage contract the model reads when the stage starts.
//
//go:embed CONTEXT.md
var contract string

// Contract is the stage contract as a prompt source.
var Contract = prompt.New("stages/execute/CONTEXT.md", contract)
