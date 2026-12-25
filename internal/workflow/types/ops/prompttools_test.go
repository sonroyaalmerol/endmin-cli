package ops

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// TestTechnicianPromptsNameOnlyTheirTools: the worker brief and every
// platform's notes reach a technician, which has only its own tools.
func TestTechnicianPromptsNameOnlyTheirTools(t *testing.T) {
	p := newParts(nil, adapter.Deps{}, nil)
	offered := slices.Clone(native)
	for _, tool := range p.technician(p.kit) {
		offered = append(offered, tool.Spec.Name)
	}
	for _, source := range []*prompt.Source{workerPrompt, linuxNotes, windowsNotes, networkNotes, kubernetesNotes} {
		for _, name := range source.Tools() {
			if !slices.Contains(offered, name) {
				t.Errorf("%s names %s, which a technician is not offered", source.Name(), name)
			}
		}
	}
}
