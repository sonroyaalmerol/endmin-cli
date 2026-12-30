package workflow

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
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
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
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

func rowCount(t *testing.T, store Store, table string) (count int) {
	t.Helper()
	err := store.handle.engine.DB.View(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&count)
	})
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func historyLen(t *testing.T, store Store) int {
	t.Helper()
	history, err := store.ReadMetricHistory(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return len(history)
}

func TestAFailedCompactionNeitherLosesNorDuplicatesMetrics(t *testing.T) {
	store := openRunStore(t, t.TempDir())
	appendCalls(t, store, "", 0, metricBatch-1)
	if indexed := rowCount(t, store, "stream_index"); indexed != 0 {
		t.Fatalf("indexed = %d; want no compaction below a full batch", indexed)
	}
	execSQL(t, store, `CREATE TRIGGER refuse BEFORE DELETE ON metric_tail BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	if err := appendCall(t, store, "", metricBatch-1); err == nil {
		t.Fatal("append succeeded; want the failed compaction reported")
	}
	if got := historyLen(t, store); got != metricBatch {
		t.Fatalf("history has %d records; want all %d kept despite the failure", got, metricBatch)
	}
	execSQL(t, store, "DROP TRIGGER refuse")
	appendCalls(t, store, "", metricBatch, metricBatch+1)
	if tail, got := rowCount(t, store, "metric_tail"), historyLen(t, store); tail != 1 || got != metricBatch+1 {
		t.Fatalf("tail = %d, history = %d; want a full batch compacted once", tail, got)
	}
}

func TestARunReadsItsCompactedAndNewMetricsInOrder(t *testing.T) {
	store := openRunStore(t, t.TempDir())
	id, _, err := store.CreateRun(CreateRunOpts{Task: "a task"})
	if err != nil {
		t.Fatal(err)
	}
	appendCalls(t, store, id, 0, metricBatch+3)
	if tail := rowCount(t, store, "metric_tail"); tail != 3 {
		t.Fatalf("tail = %d; want 3 records after one compaction", tail)
	}
	got, err := store.ReadMetrics(id)
	ordered := slices.IsSortedFunc(got, func(a, b metrics.Envelope) int { return a.Timestamp.Compare(b.Timestamp) })
	if err != nil || len(got) != metricBatch+3 || !ordered {
		t.Fatalf("read %d records, ordered %t, %v; want all %d oldest first", len(got), ordered, err, metricBatch+3)
	}
}

func TestAMetricTooLargeToCompactIsRefused(t *testing.T) {
	store := openRunStore(t, t.TempDir())
	data := json.RawMessage(`"` + strings.Repeat("x", segment.MaxPayloadBytes) + `"`)
	err := store.AppendMetric("", metrics.Envelope{Timestamp: recordedAt, Kind: "call", Data: data})
	if !errors.Is(err, segment.ErrPayloadTooLarge) {
		t.Fatalf("append = %v; want %v", err, segment.ErrPayloadTooLarge)
	}
}

func TestTheRecordLeftBehindABatchWaitsForTheNextOne(t *testing.T) {
	store := openRunStore(t, t.TempDir())
	execSQL(t, store, `CREATE TRIGGER refuse BEFORE DELETE ON metric_tail BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	appendCalls(t, store, "", 0, metricBatch-1)
	if err := appendCall(t, store, "", metricBatch-1); err == nil {
		t.Fatal("append succeeded; want the refused compaction")
	}
	execSQL(t, store, "DROP TRIGGER refuse")
	appendCalls(t, store, "", metricBatch, metricBatch+2)
	if tail := rowCount(t, store, "metric_tail"); tail != 2 {
		t.Fatalf("tail = %d; want the 2 records short of a batch to stay", tail)
	}
}

func appendBulkyBatch(t *testing.T, store Store, at time.Time) {
	t.Helper()
	random := rand.NewChaCha8([32]byte{})
	raw := make([]byte, 9000)
	for range metricBatch {
		if _, err := random.Read(raw); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AppendMetric("", metrics.Envelope{Timestamp: at, Kind: "call", Data: data}); err != nil {
			t.Fatal(err)
		}
	}
}

func twoSegments(t *testing.T, sealed, tail time.Time) (Store, []string, func() []string) {
	t.Helper()
	dir := t.TempDir()
	store := openRunStore(t, dir)
	appendBulkyBatch(t, store, sealed)
	appendBulkyBatch(t, store, tail)
	segments := func() []string {
		found, err := filepath.Glob(filepath.Join(dir, "storage", "metrics", "segments", "*"))
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	before := segments()
	if len(before) != 2 {
		t.Fatalf("segments = %v; want a sealed segment and the tail", before)
	}
	return store, before, segments
}

var (
	oldMetrics    = recordedAt
	recentMetrics = recordedAt.Add(time.Hour)
	pruneLimit    = recordedAt.Add(time.Minute)
)

func TestPruneRemovesASealedSegmentWithoutLiveMetrics(t *testing.T) {
	store, before, segments := twoSegments(t, oldMetrics, recentMetrics)
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(before[0], future, future); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PruneMetricHistory(pruneLimit); err != nil {
		t.Fatal(err)
	}
	if left, got := segments(), historyLen(t, store); len(left) != 1 || got != metricBatch {
		t.Fatalf("segments = %v with %d records; want the tail alone with its records", left, got)
	}
}

func TestPruneKeepsASealedSegmentThatHoldsLiveMetrics(t *testing.T) {
	store, _, segments := twoSegments(t, recentMetrics, oldMetrics)
	if _, err := store.PruneMetricHistory(pruneLimit); err != nil {
		t.Fatal(err)
	}
	if left, got := segments(), historyLen(t, store); len(left) != 2 || got != metricBatch {
		t.Fatalf("segments = %v with %d records; want both segments and the recent records", left, got)
	}
}

func TestAPruneThatDoesNotCommitKeepsEverySegment(t *testing.T) {
	store, _, segments := twoSegments(t, oldMetrics, recentMetrics)
	execSQL(t, store,
		"CREATE TABLE parent (id INTEGER PRIMARY KEY)",
		"CREATE TABLE child (parent INTEGER REFERENCES parent (id) DEFERRABLE INITIALLY DEFERRED)",
		"CREATE TRIGGER refuse AFTER DELETE ON stream_index BEGIN INSERT INTO child VALUES (1); END")
	if _, err := store.PruneMetricHistory(pruneLimit); err == nil {
		t.Fatal("prune succeeded; want the refused commit reported")
	}
	if left, got := segments(), historyLen(t, store); len(left) != 2 || got != 2*metricBatch {
		t.Fatalf("segments = %v with %d records; want nothing removed", left, got)
	}
}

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

func TestACompactionLeavesAPartialBatchQueued(t *testing.T) {
	store := openRunStore(t, t.TempDir())
	appendCalls(t, store, "", 0, 1)
	err := store.handle.engine.DB.Update(t.Context(), func(tx *sql.Tx) error {
		return compactMetrics(tx, store.handle.metrics)
	})
	if tail, indexed := rowCount(t, store, "metric_tail"), rowCount(t, store, "stream_index"); err != nil || tail != 1 || indexed != 0 {
		t.Fatalf("tail = %d, indexed = %d, %v; want the record left queued", tail, indexed, err)
	}
}

func TestAPrunedGapInTheQueueDoesNotFlushAPartialBatch(t *testing.T) {
	store := openRunStore(t, t.TempDir())
	recent := int(pruneLimit.Sub(recordedAt) / time.Second)
	appendCalls(t, store, "", recent, recent+1)
	for range metricBatch - 3 {
		appendCalls(t, store, "", 0, 1)
	}
	appendCalls(t, store, "", recent, recent+1)
	if _, err := store.PruneMetricHistory(pruneLimit); err != nil {
		t.Fatal(err)
	}
	appendCalls(t, store, "", recent, recent+1)
	if tail, indexed := rowCount(t, store, "metric_tail"), rowCount(t, store, "stream_index"); tail != 3 || indexed != 0 {
		t.Fatalf("tail = %d, indexed = %d; want the 3 records queued until a batch is full", tail, indexed)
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
