package testkit

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

// EmptyChoice says whether a tool's schema offers an empty string in an enum.
func EmptyChoice(t testing.TB, schema json.RawMessage) bool {
	t.Helper()
	var root any
	if len(schema) == 0 {
		return false
	}
	must.OK(t, json.Unmarshal(schema, &root))
	return emptyChoice(root)
}

func emptyChoice(node any) bool {
	switch node := node.(type) {
	case map[string]any:
		if enum, ok := node["enum"].([]any); ok && slices.Contains(enum, any("")) {
			return true
		}
		for _, child := range node {
			if emptyChoice(child) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(node, emptyChoice)
	}
	return false
}
