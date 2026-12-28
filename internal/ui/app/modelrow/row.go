// Package modelrow describes a model as one row of a list the user picks from.
package modelrow

import (
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/pages"
)

type Row struct {
	ID          string
	Provider    string
	Name        string
	Description string
	Unavailable bool
}

func ListedEffort(efforts map[string][]string, key string) (string, string) {
	if base, effort := spec.SplitEffort(key); effort != "" {
		return base, effort
	}
	if _, ok := efforts[key]; ok {
		return key, ""
	}
	base, effort := spec.SplitAgyEffort(key)
	if effort != "" && slices.Contains(efforts[base], effort) {
		return base, effort
	}
	return key, ""
}

func Label(row Row) string {
	if _, rest, ok := pages.SplitModelID(row.ID); ok {
		return rest
	}
	return row.ID
}

const (
	kindDecision = "decision"
	kindAgent    = "agent"

	maxDocParts = 4

	decisionDoc = "Decision model: answers the classifier's questions with probabilities and writes no text, so it can only be the classifier."
	agentDoc    = "Agent: runs its own tools and requests, through its own login."
)

func Kind(id string) string {
	switch {
	case spec.IsDecisionModel(id):
		return kindDecision
	case spec.IsAntigravity(id):
		return kindAgent
	}
	return ""
}

func Writes(id string) bool { return !spec.IsDecisionModel(id) }

func Tag(row Row) string {
	if row.Unavailable {
		return "[unavailable]"
	}
	if row.Provider == "" {
		return ""
	}
	if kind := Kind(row.ID); kind != "" {
		return "[" + row.Provider + " · " + kind + "]"
	}
	return "[" + row.Provider + "]"
}

func Doc(row Row) string {
	parts := make([]string, 0, maxDocParts)
	if row.Unavailable {
		parts = append(parts, "Not in the current model list.")
	}
	if row.Name != "" {
		parts = append(parts, row.Name+".")
	}
	if row.Description != "" && row.Description != row.Name {
		parts = append(parts, strings.TrimSuffix(row.Description, ".")+".")
	}
	switch Kind(row.ID) {
	case kindDecision:
		parts = append(parts, decisionDoc)
	case kindAgent:
		parts = append(parts, agentDoc)
	}
	return strings.Join(parts, " ")
}

func WithEffort(label, effort string) string {
	if effort == "" {
		return label
	}
	return label + " · " + effort
}
