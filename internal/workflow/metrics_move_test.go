package workflow

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/packed"
)

var recordedAt = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

const keptRun = "run-kept01"

func glossaryProject(t *testing.T) string {
	t.Helper()
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, glossary.File), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return project
}

func openRunStore(t *testing.T, dir string) Store {
	t.Helper()
	store, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func TestMetricHistoryStartsAtTheGivenTime(t *testing.T) {
	store := openRunStore(t, t.TempDir())
	for _, i := range []int{2, 0, 1} {
		if err := store.AppendMetric("", metrics.Envelope{Timestamp: recordedAt.Add(time.Duration(i) * time.Second), Kind: "call", Data: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.ReadMetricHistory(recordedAt.Add(time.Second))
	if err != nil || len(got) != 2 || !got[0].Timestamp.Before(got[1].Timestamp) {
		t.Fatalf("history = %+v, %v; want the two records from the time on, oldest first", got, err)
	}
}

func TestPruneDropsOnlyTheMetricsBeforeTheLimit(t *testing.T) {
	store := openRunStore(t, t.TempDir())
	for i := range 3 {
		if err := store.AppendMetric("", metrics.Envelope{Timestamp: recordedAt.Add(time.Duration(i) * time.Second), Kind: "call", Data: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := store.PruneMetricHistory(recordedAt.Add(2 * time.Second))
	if err != nil || removed != 2 {
		t.Fatalf("prune = %d, %v; want the 2 older records", removed, err)
	}
	left, err := store.ReadMetricHistory(time.Time{})
	if err != nil || len(left) != 1 {
		t.Fatalf("history has %d records, %v; want the record at the limit", len(left), err)
	}
}

func appendCall(t *testing.T, store Store, run string, i int) error {
	t.Helper()
	return store.AppendMetric(run, metrics.Envelope{Timestamp: recordedAt.Add(time.Duration(i) * time.Second), Kind: "call", Data: json.RawMessage(`{}`)})
}

func appendCalls(t *testing.T, store Store, run string, from, to int) {
	t.Helper()
	for i := from; i < to; i++ {
		if err := appendCall(t, store, run, i); err != nil {
			t.Fatal(err)
		}
	}
}

func execSQL(t *testing.T, store Store, statements ...string) {
	t.Helper()
	err := store.handle.engine.DB.Update(t.Context(), func(tx *sql.Tx) error {
		for _, statement := range statements {
			if _, err := tx.ExecContext(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestARunReadsItsMetricsInOrder(t *testing.T) {
	store := openRunStore(t, t.TempDir())
	id, _, err := store.CreateRun(CreateRunOpts{Task: "a task"})
	if err != nil {
		t.Fatal(err)
	}
	const count = 20
	appendCalls(t, store, id, 0, count)
	appendCalls(t, store, "", 0, 1)
	got, err := store.ReadMetrics(id)
	ordered := slices.IsSortedFunc(got, func(a, b metrics.Envelope) int { return a.Timestamp.Compare(b.Timestamp) })
	if err != nil || len(got) != count || !ordered {
		t.Fatalf("read %d records, ordered %t, %v; want all %d oldest first", len(got), ordered, err, count)
	}
}

func TestAMetricThatIsTooLargeIsRefused(t *testing.T) {
	store := openRunStore(t, t.TempDir())
	data := json.RawMessage(`"` + strings.Repeat("x", packed.MaxBytes) + `"`)
	err := store.AppendMetric("", metrics.Envelope{Timestamp: recordedAt, Kind: "call", Data: data})
	if !errors.Is(err, packed.ErrTooLarge) {
		t.Fatalf("append = %v; want %v", err, packed.ErrTooLarge)
	}
}

var pruneLimit = recordedAt.Add(time.Minute)

func handoffRun(t *testing.T) (Store, string, string) {
	t.Helper()
	project := glossaryProject(t)
	store := openRunStore(t, t.TempDir())
	id, _, err := store.CreateRun(CreateRunOpts{Cwd: project, Task: "a task"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if err := store.WriteFile(store.ArtifactPath(id, StageResearch), fmt.Appendf(nil, "# Draft %d\n", i), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return store, id, project
}

func researchURI(id string) artifact.URI {
	return artifact.URI{Scope: handoffScope, RunID: id, Stage: Stages[StageResearch].Name, Name: "research"}
}

func TestAHandoffWriteAddsARevisionBoundToTheProjectGlossary(t *testing.T) {
	store, id, project := handoffRun(t)
	want, err := glossary.Hash(project)
	if err != nil || want == "" {
		t.Fatalf("glossary hash = %q, %v; want a hash to bind", want, err)
	}
	got, err := store.handle.engine.Artifacts.Read(t.Context(), researchURI(id), 0)
	if err != nil || got.Rev != 2 || string(got.Content) != "# Draft 1\n" || got.GlossaryHash != want {
		t.Fatalf("latest = %+v, %v; want revision 2 bound to %s", got, err, want)
	}
}

func TestRemovingARunDropsItsHandoffRevisions(t *testing.T) {
	store, id, _ := handoffRun(t)
	if err := store.Remove(store.RunDir(id)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.handle.engine.Artifacts.Read(t.Context(), researchURI(id), 1); !errors.Is(err, artifact.ErrNotFound) {
		t.Fatalf("read after removal = %v; want ErrNotFound", err)
	}
}

func TestOpenReadOnlyReportsADirectoryWithoutAStore(t *testing.T) {
	if _, err := OpenReadOnly(t.TempDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("open = %v; want %v", err, fs.ErrNotExist)
	}
}

func openReadOnly(t *testing.T, dir string) Store {
	t.Helper()
	store, err := OpenReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func readOnlyStore(t *testing.T) Store {
	t.Helper()
	dir := t.TempDir()
	writer, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.SaveState(keptRun, State{SessionID: "saved"}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return openReadOnly(t, dir)
}

func TestAReadOnlyStoreReadsWhatAClosedWriterLeft(t *testing.T) {
	state, err := readOnlyStore(t).ReadState(keptRun)
	if err != nil || state.SessionID != "saved" {
		t.Fatalf("state = %+v, %v; want the saved session", state, err)
	}
}

func TestAReadOnlyStoreRefusesFileWrites(t *testing.T) {
	store := readOnlyStore(t)
	if err := store.WriteFile(filepath.Join(store.RunDir(keptRun), "task.md"), []byte("x"), 0o600); !errors.Is(err, ErrVFSReadOnly) {
		t.Fatalf("write = %v; want %v", err, ErrVFSReadOnly)
	}
}

func TestAReadOnlyStoreRefusesMetrics(t *testing.T) {
	if err := appendCall(t, readOnlyStore(t), "", 0); !errors.Is(err, ErrVFSReadOnly) {
		t.Fatalf("append = %v; want %v", err, ErrVFSReadOnly)
	}
}

func TestAReadOnlyStoreRefusesPruning(t *testing.T) {
	if _, err := readOnlyStore(t).PruneMetricHistory(pruneLimit); !errors.Is(err, ErrVFSReadOnly) {
		t.Fatalf("prune = %v; want %v", err, ErrVFSReadOnly)
	}
}

func TestAReadOnlyStoreRefusesTidying(t *testing.T) {
	if _, err := readOnlyStore(t).Tidy(time.Time{}); !errors.Is(err, ErrVFSReadOnly) {
		t.Fatalf("tidy = %v; want %v", err, ErrVFSReadOnly)
	}
}

func TestReadStateSeesAWriteThroughAnotherConnection(t *testing.T) {
	dir := t.TempDir()
	store := openRunStore(t, dir)
	if _, err := store.ReadState(keptRun); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("read = %v; want no state yet", err)
	}
	other, err := storage.OpenEngine(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := other.Close(); err != nil {
			t.Error(err)
		}
	})
	fsys, err := NewVFS(other, store.Workspace(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range []string{"first", "second"} {
		if err := fsys.WriteFile(filepath.Join(store.RunDir(keptRun), "state.json"), []byte(`{"sessionId":"`+session+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if state, err := store.ReadState(keptRun); err != nil || state.SessionID != session {
			t.Fatalf("state = %+v, %v; want session %s", state, err, session)
		}
	}
}

func TestChangingAReadStateDoesNotChangeTheNextRead(t *testing.T) {
	store := openRunStore(t, t.TempDir())
	const receipt = `{"worker":"discover"}`
	if err := store.SaveState(keptRun, State{FastTouched: []string{"a.go"}, Receipts: []json.RawMessage{json.RawMessage(receipt)}}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		state, err := store.ReadState(keptRun)
		if err != nil || !slices.Equal(state.FastTouched, []string{"a.go"}) {
			t.Fatalf("touched = %v, %v; want the saved file", state.FastTouched, err)
		}
		if len(state.Receipts) != 1 || string(state.Receipts[0]) != receipt {
			t.Fatalf("receipts = %s; want the saved %s", state.Receipts, receipt)
		}
		state.FastTouched[0] = "changed"
		state.Receipts[0][0] = '['
	}
}

func TestAReadOnlyStoreRefusesStateUpdatesWithoutCreatingLocks(t *testing.T) {
	store := readOnlyStore(t)
	if _, err := store.UpdateState(keptRun, func(st *State) { st.Recoveries++ }); !errors.Is(err, ErrVFSReadOnly) {
		t.Fatalf("update = %v; want %v", err, ErrVFSReadOnly)
	}
	assertNoLocks(t, store)
}

func TestAReadOnlyStoreRefusesTheAdvanceLockWithoutCreatingIt(t *testing.T) {
	store := readOnlyStore(t)
	if _, err := store.AcquireAdvanceLock(keptRun); !errors.Is(err, ErrVFSReadOnly) {
		t.Fatalf("lock = %v; want %v", err, ErrVFSReadOnly)
	}
	assertNoLocks(t, store)
}

func assertNoLocks(t *testing.T, store Store) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(store.AgentDir, locksDirName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("locks stat = %v; want no lock directory", err)
	}
}

func TestAppendingToAHandoffNeedsOnlyOneConnection(t *testing.T) {
	store, id, _ := handoffRun(t)
	held, release := make(chan struct{}), make(chan struct{})
	var readers sync.WaitGroup
	defer readers.Wait()
	defer close(release)
	for range 3 {
		readers.Go(func() {
			err := store.handle.engine.DB.View(t.Context(), func(*sql.Tx) error {
				held <- struct{}{}
				<-release
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		})
		<-held
	}
	appended := make(chan error, 1)
	readers.Go(func() {
		appended <- store.AppendFile(store.ArtifactPath(id, StageResearch), []byte("more\n"), 0o600)
	})
	select {
	case err := <-appended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("append did not finish; want it to read the handoff in its own transaction")
	}
}

func TestCreateExclusiveReportsAHandoffWithoutReadingIt(t *testing.T) {
	store, id, _ := handoffRun(t)
	execSQL(t, store, "DELETE FROM artifacts")
	err := store.CreateExclusive(store.ArtifactPath(id, StageResearch), []byte("x"), 0o600)
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("create = %v; want %v", err, fs.ErrExist)
	}
}
