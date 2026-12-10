package llm

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestArgKeysMatchSchemas(t *testing.T) {
	w := workspace{root: t.TempDir()}
	cases := []struct {
		name     string
		keys     []string
		required []string
	}{
		{ReadFileToolName, ReadFileArgKeys, ReadFileRequiredKeys},
		{EditFileToolName, EditFileArgKeys, EditFileRequiredKeys},
		{GlobFilesToolName, GlobFilesArgKeys, GlobFilesRequiredKeys},
		{GrepSearchToolName, GrepSearchArgKeys, GrepSearchRequiredKeys},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var schema struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			}
			if err := json.Unmarshal(toolFor(t, w, tc.name).Parameters, &schema); err != nil {
				t.Fatalf("%s schema: %v", tc.name, err)
			}
			properties := make([]string, 0, len(schema.Properties))
			for key := range schema.Properties {
				properties = append(properties, key)
			}
			want := slices.Clone(tc.keys)
			slices.Sort(properties)
			slices.Sort(want)
			if !slices.Equal(properties, want) {
				t.Fatalf("%s properties = %v, want %v", tc.name, properties, want)
			}
			if !slices.Equal(schema.Required, tc.required) {
				t.Fatalf("%s required = %v, want %v", tc.name, schema.Required, tc.required)
			}
		})
	}
}
