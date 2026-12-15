package toolkit_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

func TestCompactKeepsTheStartAndTheEnd(t *testing.T) {
	var lines []string
	for i := range 300 {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	got := toolkit.Compact(strings.Join(lines, "\n"), 100)
	if !strings.HasPrefix(got, "line 0\n") || !strings.HasSuffix(got, "line 299") || !strings.Contains(got, "… 200 lines omitted …") {
		t.Fatalf("Compact = %q", got)
	}
	repeated := toolkit.Compact("start\nsame\nsame\nsame\nsame\nend", 0)
	if repeated != "start\nsame\n… previous line repeated 3 more times\nend" {
		t.Fatalf("repeats = %q", repeated)
	}
}

func TestTheDriverBlocksToolKindsAndRedactsResults(t *testing.T) {
	echo := toolkit.Tool{
		Spec: adapter.ToolSpec{Name: "echo"},
		Run: func(_ context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Text string `json:"text"`
			}
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			update("progress " + args.Text)
			return toolkit.Text(args.Text), nil
		},
	}
	driver, err := toolkit.NewDriver([]toolkit.Tool{echo}, toolkit.Options{
		Blocked: map[string]string{"bash": "use the ops tools"},
		Redact:  func(text string) string { return strings.ReplaceAll(text, "s3cret", "{{secret:x}}") },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bash", "run_shell_command", "shell"} {
		if block, _ := driver.OnToolCall(t.Context(), adapter.ToolCallEvent{ToolName: name}); block == nil || !block.Block {
			t.Errorf("%s was not blocked", name)
		}
	}
	if block, _ := driver.OnToolCall(t.Context(), adapter.ToolCallEvent{ToolName: "read_file"}); block != nil {
		t.Errorf("read_file was blocked")
	}
	var updates []string
	result, err := driver.Execute(t.Context(), "echo", "", json.RawMessage(`{"text":"the s3cret"}`), func(text string) { updates = append(updates, text) })
	if err != nil || result.Text != "the {{secret:x}}" || len(updates) != 1 || updates[0] != "progress the {{secret:x}}" {
		t.Fatalf("result %q, updates %q, err %v", result.Text, updates, err)
	}
	if bad, _ := driver.Execute(t.Context(), "echo", "", json.RawMessage(`{"txt":"typo"}`), nil); !bad.IsError {
		t.Fatal("an unknown argument was accepted")
	}
	if _, err := toolkit.NewDriver([]toolkit.Tool{echo, echo}, toolkit.Options{}); err == nil {
		t.Fatal("two tools with one name were accepted")
	}
}
