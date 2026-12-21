package toolloop

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
)

// In `lint | tail` the exit code is tail's; a lint that failed must still
// read as failed, or a checkpoint passes with its issues left.
func TestBashSaysWhenAnEarlierPipelineStageFailed(t *testing.T) {
	tool := bashTool(workspace{root: t.TempDir(), guard: guard.Off})
	for _, tc := range []struct {
		command, exit string
		noted         bool
	}{
		{"echo issues; false | tail -n 5", "exit code: 0", true},
		{"yes | head -n 1", "exit code: 0", false},
		{"true | false", "exit code: 1", false},
		{"echo done # a trailing comment", "exit code: 0", false},
		{"false | cat\nexit 3", "exit code: 3", false},
		{"echo warned >&2; false | true", "stderr:\nwarned\nexit code: 0", true},
	} {
		args, _ := json.Marshal(map[string]string{"command": tc.command})
		out, err := tool.Run(t.Context(), args)
		if err != nil {
			out = err.Error()
		}
		if !strings.Contains(out, tc.exit) || strings.Contains(out, "pipeline exit codes") != tc.noted || strings.Contains(out, "endmin-pipestatus") {
			t.Errorf("%q: %q, want %q and a pipeline note %v", tc.command, out, tc.exit, tc.noted)
		}
	}
}
