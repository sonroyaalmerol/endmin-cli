package spec

import (
	"fmt"
	"strings"
)

type StageRef struct {
	Stage StageID
	Path  string
}

type StageInput struct {
	Task      string
	Prev      []StageRef
	Notes     []string
	Overrides string
}

func (in StageInput) String() string {
	parts := []string{"Task: " + strings.TrimSpace(in.Task)}
	if len(in.Prev) > 0 {
		refs := make([]string, len(in.Prev))
		for i, ref := range in.Prev {
			refs[i] = fmt.Sprintf("- %s: %s", ref.Stage, ref.Path)
		}
		parts = append(parts, "Previous outputs:", strings.Join(refs, "\n"))
	}
	notes := make([]string, 0, len(in.Notes))
	for _, note := range in.Notes {
		if trimmed := strings.TrimSpace(note); trimmed != "" {
			notes = append(notes, "- "+trimmed)
		}
	}
	if len(notes) > 0 {
		parts = append(parts, "Notes:", strings.Join(notes, "\n"))
	}
	if overrides := strings.TrimSpace(in.Overrides); overrides != "" {
		parts = append(parts, "Overrides:", overrides)
	}
	return strings.Join(parts, "\n")
}
