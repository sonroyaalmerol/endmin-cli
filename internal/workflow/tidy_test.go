package workflow_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

func TestTidyKeepsRunsUntilTheLimit(t *testing.T) {
	store, err := workflow.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	id, _, err := store.CreateRun(workflow.CreateRunOpts{Cwd: t.TempDir(), Task: "a task"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveState(id, workflow.State{SessionID: "s"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateState(id, func(state *workflow.State) { state.SessionID = "t" }); err != nil {
		t.Fatal(err)
	}
	if removed, err := store.Tidy(time.Time{}); err != nil || removed != 0 {
		t.Fatalf("tidy without a limit = %d, %v; want no run removed", removed, err)
	}
	if removed, err := store.Tidy(time.Now().Add(-time.Hour)); err != nil || removed != 0 {
		t.Fatalf("tidy before the run changed = %d, %v; want no run removed", removed, err)
	}
	if _, err := store.ReadState(id); err != nil {
		t.Fatalf("the run is gone: %v", err)
	}
	locks := func() int {
		files, err := filepath.Glob(filepath.Join(store.AgentDir, "workflow-locks", id+".*.lock"))
		if err != nil {
			t.Fatal(err)
		}
		return len(files)
	}
	if locks() == 0 {
		t.Fatal("the locks of a run that is there are gone")
	}
	if removed, err := store.Tidy(time.Now().Add(time.Hour)); err != nil || removed != 1 {
		t.Fatalf("tidy = %d, %v", removed, err)
	}
	if locks() != 0 {
		t.Fatal("the locks of a removed run stayed")
	}
	if _, err := store.ReadState(id); err == nil {
		t.Fatal("the old run stayed")
	}
}
