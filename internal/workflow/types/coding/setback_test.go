package coding

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

func TestOnlyAFailedPassCountsAsAWorkerFailure(t *testing.T) {
	e, marker := inExecute(t, nil)
	for _, failed := range []bool{true, false} {
		e.recordImplementResult(t.Context(), marker.ID, "pass", nil, adapter.ToolResult{IsError: failed}, nil, passImplement)
	}
	st, err := e.store.ReadState(marker.ID)
	must.OK(t, err)
	if st.WorkerFailures != 1 {
		t.Fatalf("WorkerFailures = %d, want 1 for one failed and one finished pass", st.WorkerFailures)
	}
}
