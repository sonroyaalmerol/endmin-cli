package workflow_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/kv"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

func TestTidyDropsRetiredDataAndKeepsRunsUntilTheLimit(t *testing.T) {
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
	if err := store.DB().Update(func(tx *kv.Tx) error {
		return tx.Put("kedge", "old", make([]byte, 1<<20))
	}); err != nil {
		t.Fatal(err)
	}
	size := func() int64 {
		info, err := os.Stat(filepath.Join(store.AgentDir, "workflow-store.db"))
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	if size() < 1<<20 {
		t.Fatal("the retired data was not stored")
	}
	for _, before := range []time.Time{{}, time.Now().Add(-time.Hour)} {
		if removed, err := store.Tidy(before); err != nil || removed != 0 {
			t.Fatalf("tidy(%v) = %d, %v", before, removed, err)
		}
	}
	if size() > 1<<19 {
		t.Fatalf("the store still takes %d bytes", size())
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
