package changes

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	must.OK(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
}

// What a called workflow committed counts, as does what it left uncommitted;
// what was already changed before, and stayed so, does not.
func TestSinceSeesCommittedAndUncommittedChanges(t *testing.T) {
	dir := t.TempDir()
	testkit.GitInitEmpty(t, dir)
	write(t, dir, "a.go", "a")
	write(t, dir, "b.go", "b")
	write(t, dir, "c.go", "c")
	testkit.GitCommitAll(t, dir, "init")
	write(t, dir, "dirty.go", "before the call")
	before, err := Take(t.Context(), dir)
	must.OK(t, err)
	write(t, dir, "a.go", "committed by the callee")
	testkit.GitCommitTracked(t, dir, "callee")
	write(t, dir, "b.go", "left uncommitted")
	write(t, dir, "new.go", "untracked")
	got, err := Since(t.Context(), dir, before)
	must.OK(t, err)
	if want := []string{"a.go", "b.go", "new.go"}; !slices.Equal(got, want) {
		t.Fatalf("changed = %v, want %v", got, want)
	}
}

func TestUntrackedBytecodeIsNoChange(t *testing.T) {
	dir := t.TempDir()
	testkit.GitInitEmpty(t, dir)
	for _, cache := range []string{"kept/__pycache__", "api/__pycache__"} {
		must.OK(t, os.MkdirAll(filepath.Join(dir, cache), 0o700))
	}
	write(t, dir, "kept/__pycache__/a.pyc", "tracked")
	testkit.GitCommitAll(t, dir, "init")
	before, err := Take(t.Context(), dir)
	must.OK(t, err)
	write(t, dir, "api/__pycache__/price.pyc", "left by a test run")
	write(t, dir, "kept/__pycache__/a.pyc", "a tracked file still counts")
	write(t, dir, "api/price.py", "new")
	got, err := Since(t.Context(), dir, before)
	must.OK(t, err)
	if want := []string{"api/price.py", "kept/__pycache__/a.pyc"}; !slices.Equal(got, want) {
		t.Fatalf("changed = %v, want %v", got, want)
	}
}

func TestSnapshotKeepsItsKeysThroughJSONAndCBOR(t *testing.T) {
	snap := Snapshot{Head: "abc", Prints: map[string]string{"a.go": "h1"}}
	raw, err := json.Marshal(snap)
	must.OK(t, err)
	if want := `{"head":"abc","prints":{"a.go":"h1"}}`; string(raw) != want {
		t.Fatalf("JSON = %s, want %s", raw, want)
	}
	var back Snapshot
	must.OK(t, json.Unmarshal(raw, &back))
	if !reflect.DeepEqual(back, snap) {
		t.Fatalf("JSON round trip = %+v, want %+v", back, snap)
	}
	data, err := cbor.Marshal(snap)
	must.OK(t, err)
	var fromCBOR Snapshot
	must.OK(t, cbor.Unmarshal(data, &fromCBOR))
	if !reflect.DeepEqual(fromCBOR, snap) {
		t.Fatalf("CBOR round trip = %+v, want %+v", fromCBOR, snap)
	}
}

func TestSnapshotReadsTheKeysStoredBeforeTheTags(t *testing.T) {
	type storedSnapshot struct {
		Head   string
		Prints map[string]string
	}
	stored, err := cbor.Marshal(storedSnapshot{Head: "abc", Prints: map[string]string{"a.go": "h1"}})
	must.OK(t, err)
	var fromCBOR Snapshot
	must.OK(t, cbor.Unmarshal(stored, &fromCBOR))
	if fromCBOR.Head != "abc" || fromCBOR.Prints["a.go"] != "h1" {
		t.Fatalf("CBOR snapshot = %+v, want the head and prints stored under the old keys", fromCBOR)
	}
	var fromJSON Snapshot
	must.OK(t, json.Unmarshal([]byte(`{"Head":"abc","Prints":{"a.go":"h1"}}`), &fromJSON))
	if fromJSON.Head != "abc" || fromJSON.Prints["a.go"] != "h1" {
		t.Fatalf("JSON snapshot = %+v, want the head and prints stored under the old keys", fromJSON)
	}
}

// A file moved with git mv is gone from where it was: both paths changed.
func TestUncommittedHoldsBothPathsOfARename(t *testing.T) {
	dir := t.TempDir()
	testkit.GitInitEmpty(t, dir)
	write(t, dir, "old.go", "a")
	testkit.GitCommitAll(t, dir, "init")
	if _, err := testkit.GitWorktree(t, dir).Move("old.go", "new.go"); err != nil {
		t.Fatal(err)
	}
	got, err := Uncommitted(t.Context(), dir)
	must.OK(t, err)
	if got["old.go"] != "-" || got["new.go"] == "" || got["new.go"] == "-" {
		t.Fatalf("uncommitted = %v, want the gone source and the new file", got)
	}
}
