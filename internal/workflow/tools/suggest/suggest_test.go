package suggest

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
)

func everything(string) bool { return true }

func last(t *testing.T, tracker *Tracker, offered func(string) bool, tool string, calls ...string) string {
	t.Helper()
	advice := ""
	for i, args := range calls {
		if advice != "" {
			t.Fatalf("advice %q came after call %d, want it on the last of %d", advice, i, len(calls))
		}
		advice = tracker.After(tool, json.RawMessage(args), offered)
	}
	return advice
}

func TestRepeatedSearchesForOneNamePointAtTheCodeGraph(t *testing.T) {
	var tracker Tracker
	searches := []string{`{"pattern":"RunLoop","path":"core"}`, `{"pattern":"func RunLoop\\("}`, `{"pattern":"\\bRunLoop\\b"}`}
	advice := last(t, &tracker, everything, toolloop.GrepSearchToolName, searches...)
	if !strings.Contains(advice, "RunLoop") || !strings.Contains(advice, codegraph.CodeDefinitionTool) {
		t.Fatalf("advice = %q, want the definition tool for RunLoop", advice)
	}
	must.Equal(t, tracker.After(toolloop.GrepSearchToolName, json.RawMessage(searches[0]), everything), "")
}

func TestSearchesForTextAreLeftAlone(t *testing.T) {
	var tracker Tracker
	text := `{"pattern":"could not open .* file"}`
	if advice := last(t, &tracker, everything, toolloop.GrepSearchToolName, text, text, text); advice != "" {
		t.Fatal(advice)
	}
}

func TestPagingThroughAFilePointsAtItsOutlineUnlessItWasEdited(t *testing.T) {
	pages := []string{`{"path":"a.go"}`, `{"path":"./a.go","offset":100}`, `{"path":"a.go","offset":200}`, `{"path":"a.go","offset":300}`}
	var paging Tracker
	if advice := last(t, &paging, everything, toolloop.ReadFileToolName, pages...); !strings.Contains(advice, codegraph.GetSymbolsTool) {
		t.Fatalf("advice = %q, want the outline tool", advice)
	}
	var editing Tracker
	last(t, &editing, everything, toolloop.ReadFileToolName, pages[:3]...)
	editing.After(toolloop.EditFileToolName, json.RawMessage(`{"edits":[{"path":"a.go","old":"x","new":"y"}]}`), everything)
	if advice := last(t, &editing, everything, toolloop.ReadFileToolName, pages[3]); advice != "" {
		t.Fatalf("advised %q though the file changed in between", advice)
	}
}

func TestAToolTheModelLacksIsNotSuggested(t *testing.T) {
	var tracker Tracker
	search := `{"pattern":"RunLoop"}`
	without := func(name string) bool { return name != codegraph.CodeCallersTool }
	if advice := last(t, &tracker, without, toolloop.GrepSearchToolName, search, search, search); advice != "" {
		t.Fatal(advice)
	}
}
