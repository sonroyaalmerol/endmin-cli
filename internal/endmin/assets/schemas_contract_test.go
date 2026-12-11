package assets

import (
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
)

func TestStageContractsMatchPipelineSchemas(t *testing.T) {
	stages := []pipeline.StageID{
		pipeline.StageResearch,
		pipeline.StageDesign,
		pipeline.StagePlan,
		pipeline.StageExecute,
	}
	for i, stage := range stages {
		path := fmt.Sprintf("workflows/endmin/stages/%02d_%s/CONTEXT.md", i+1, stage)
		data, err := fs.ReadFile(Files(), path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		headings, outcomes := outputSection(t, path, string(data))
		schema, ok := pipeline.Lookup(stage)
		if !ok {
			t.Fatalf("pipeline.Lookup(%q) missing", stage)
		}
		if !slices.Equal(headings, schema.Headings) {
			t.Errorf("%s headings = %v, want %v", path, headings, schema.Headings)
		}
		if want := schema.OutcomeEnum(); !slices.Equal(outcomes, want) {
			t.Errorf("%s outcomes = %v, want %v", path, outcomes, want)
		}
	}
}

func outputSection(t *testing.T, path, doc string) ([]string, []string) {
	t.Helper()
	var headings, outcomes []string
	found := false
	for line := range strings.SplitSeq(doc, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			if found {
				break
			}
			if strings.EqualFold(strings.TrimSpace(trimmed[3:]), "output") {
				found = true
			}
			continue
		}
		if !found || trimmed == "" {
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, "- Headings:"):
			if headings != nil {
				t.Fatalf("%s has duplicate Headings lines", path)
			}
			headings = splitSectionList(strings.TrimPrefix(trimmed, "- Headings:"))
		case strings.HasPrefix(trimmed, "- Outcomes:"):
			if outcomes != nil {
				t.Fatalf("%s has duplicate Outcomes lines", path)
			}
			outcomes = splitSectionList(strings.TrimPrefix(trimmed, "- Outcomes:"))
		default:
			t.Fatalf("%s has an unexpected line in ## Output: %q", path, trimmed)
		}
	}
	if !found {
		t.Fatalf("%s has no ## Output section", path)
	}
	if headings == nil || outcomes == nil {
		t.Fatalf("%s: headings = %v, outcomes = %v", path, headings, outcomes)
	}
	return headings, outcomes
}

func splitSectionList(value string) []string {
	var out []string
	for part := range strings.SplitSeq(value, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
