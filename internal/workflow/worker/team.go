package worker

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// Specialist is the worker for one kind of task: where its model comes from
// and what it is told beyond the instructions of the whole team.
type Specialist struct {
	Kind  string
	Role  spec.Role
	Notes *prompt.Source
}

// Team is who a workflow can hand tasks to.
type Team struct {
	// General does the tasks of several kinds, or of none a specialist covers.
	General spec.Role
	// Prompt is what every worker is told.
	Prompt      *prompt.Source
	Specialists []Specialist
}

// For is who does a task of the given kinds: the specialist when there is only
// one kind, or else the generalist, who is told the notes of every kind.
func (t Team) For(kinds ...string) (role spec.Role, text prompt.Text) {
	var involved []Specialist
	text = t.Prompt.Text()
	for _, s := range t.Specialists {
		if slices.Contains(kinds, s.Kind) {
			involved = append(involved, s)
			text = prompt.Join(text, s.Notes.Text())
		}
	}
	if len(involved) == 1 {
		return involved[0].Role, text
	}
	return t.General, text
}

// Staffed says whether any member has a model in models, and whether every
// one has.
func (t Team) Staffed(models spec.ModelConfig) (some, all bool) {
	all = len(Chain(models, t.General)) > 0
	some = all
	for _, s := range t.Specialists {
		staffed := len(Chain(models, s.Role)) > 0
		some = some || staffed
		all = all && staffed
	}
	return some, all
}
