package toolloop

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

func TestOnlyACheckThatRunsSomethingVerifies(t *testing.T) {
	for args, want := range map[string]bool{`{"kind":"test"}`: true, `{"kind":"list"}`: false, `{"kind":"prepare","runner":"go"}`: false} {
		if got := Verifies(ProjectCheckToolName, []byte(args)); got != want {
			t.Errorf("Verifies(%s) = %v, want %v because only a run check says anything about the edits", args, got, want)
		}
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
