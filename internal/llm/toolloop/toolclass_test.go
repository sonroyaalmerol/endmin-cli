package toolloop

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

func TestNativeVerificationNeedsACheckAndASuccessfulResult(t *testing.T) {
	if !NativeCheck(`{"argv":["go","test","./..."]}`) || NativeCheck(`{"argv":["go","test","-list","."]}`) {
		t.Fatal("expected only the test run to count")
	}
	if !CommandSucceeded("ok\nexit code: 0") || CommandSucceeded("exit code: 1") || CommandSucceeded("ok  example.org/p 0.01s [no tests to run]\nexit code: 0") {
		t.Fatal("expected only the passing run to count")
	}
}
func TestRunReportsClassifyTheToolLoopsOwnToolNames(t *testing.T) {
	want := map[string]string{
		ReadToolName:         metrics.ClassRead,
		EditToolName:         metrics.ClassEdit,
		WriteToolName:        metrics.ClassEdit,
		ProjectCheckToolName: metrics.ClassCheck,
		RunProgramToolName:   metrics.ClassExecute,
	}
	for name, class := range want {
		if got := metrics.ToolClass(name); got != class {
			t.Errorf("ToolClass(%q) = %q, want %q so reports count it", name, got, class)
		}
	}
}
