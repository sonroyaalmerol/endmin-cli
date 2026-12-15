package delegate

import (
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// Specialist is the worker for one kind of task: where its model comes from
// and what it is told beyond the instructions of the whole team.
type Specialist struct {
	Kind  string
	Role  spec.Role
	Notes string
}

// Team is who a workflow can hand tasks to.
type Team struct {
	// General does the tasks of several kinds, or of none a specialist covers.
	General spec.Role
	// Prompt is what every worker is told.
	Prompt      string
	Specialists []Specialist
}

// For is who does a task of the given kinds: the specialist when there is only
// one kind, or else the generalist, who is told the notes of every kind.
func (t Team) For(kinds ...string) (role spec.Role, prompt string) {
	var involved []Specialist
	prompt = strings.TrimSpace(t.Prompt)
	for _, s := range t.Specialists {
		if slices.Contains(kinds, s.Kind) {
			involved = append(involved, s)
			prompt += "\n\n" + strings.TrimSpace(s.Notes)
		}
	}
	if len(involved) == 1 {
		return involved[0].Role, prompt
	}
	return t.General, prompt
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
