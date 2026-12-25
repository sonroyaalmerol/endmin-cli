package changes

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
)

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// What a called workflow committed counts, as does what it left uncommitted;
// what was already changed before, and stayed so, does not.
func TestSinceSeesCommittedAndUncommittedChanges(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "init", "-q")
	write(t, dir, "a.go", "a")
	write(t, dir, "b.go", "b")
	write(t, dir, "c.go", "c")
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-qm", "init")
	write(t, dir, "dirty.go", "before the call")
	before, err := Take(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.go", "committed by the callee")
	run(t, dir, "commit", "-qam", "callee")
	write(t, dir, "b.go", "left uncommitted")
	write(t, dir, "new.go", "untracked")
	got, err := Since(t.Context(), dir, before)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.go", "b.go", "new.go"}; !slices.Equal(got, want) {
		t.Fatalf("changed = %v, want %v", got, want)
	}
}

func TestSnapshotKeepsItsKeysThroughJSONAndCBOR(t *testing.T) {
	snap := Snapshot{Head: "abc", Prints: map[string]string{"a.go": "h1"}}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"head":"abc","prints":{"a.go":"h1"}}`; string(raw) != want {
		t.Fatalf("JSON = %s, want %s", raw, want)
	}
	var back Snapshot
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, snap) {
		t.Fatalf("JSON round trip = %+v, want %+v", back, snap)
	}
	data, err := cbor.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var fromCBOR Snapshot
	if err := cbor.Unmarshal(data, &fromCBOR); err != nil {
		t.Fatal(err)
	}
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
	if err != nil {
		t.Fatal(err)
	}
	var fromCBOR Snapshot
	if err := cbor.Unmarshal(stored, &fromCBOR); err != nil {
		t.Fatal(err)
	}
	if fromCBOR.Head != "abc" || fromCBOR.Prints["a.go"] != "h1" {
		t.Fatalf("CBOR snapshot = %+v, want the head and prints stored under the old keys", fromCBOR)
	}
	var fromJSON Snapshot
	if err := json.Unmarshal([]byte(`{"Head":"abc","Prints":{"a.go":"h1"}}`), &fromJSON); err != nil {
		t.Fatal(err)
	}
	if fromJSON.Head != "abc" || fromJSON.Prints["a.go"] != "h1" {
		t.Fatalf("JSON snapshot = %+v, want the head and prints stored under the old keys", fromJSON)
	}
}

// A file moved with git mv is gone from where it was: both paths changed.
func TestUncommittedHoldsBothPathsOfARename(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "init", "-q")
	write(t, dir, "old.go", "a")
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-qm", "init")
	run(t, dir, "mv", "old.go", "new.go")
	got, err := Uncommitted(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if got["old.go"] != "-" || got["new.go"] == "" || got["new.go"] == "-" {
		t.Fatalf("uncommitted = %v, want the gone source and the new file", got)
	}
}
