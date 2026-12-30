package adapter

import (
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/flow"
)

// Stages are what the host knows of the stages of a type's runs. A nil Stages
// is that of a type without any.
type Stages struct {
	Flow *flow.Definition
	// Tools are the tools a stage offers.
	Tools func(stage int) []string
}

// Valid says whether a run can be in the stage.
func (s *Stages) Valid(stage int) bool { return s != nil && s.Flow.Valid(stage) }

// Name is the name of a stage; empty when a run cannot be in it.
func (s *Stages) Name(stage int) string {
	if !s.Valid(stage) {
		return ""
	}
	return s.Flow.StageName(stage)
}

// Stage is the definition of a stage; empty when a run cannot be in it.
func (s *Stages) Stage(stage int) flow.Stage {
	if !s.Valid(stage) {
		return flow.Stage{}
	}
	return s.Flow.Stages[stage]
}

// Offers says whether a stage offers the tool.
func (s *Stages) Offers(stage int, tool string) bool {
	return s.Valid(stage) && slices.Contains(s.Tools(stage), tool)
}
