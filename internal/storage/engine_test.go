package storage_test

import (
	"database/sql"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/packed"
)

func openEngine(t *testing.T, agentDir string) *storage.Engine {
	t.Helper()
	engine, err := storage.OpenEngine(t.Context(), agentDir)
	if err != nil {
		t.Fatalf("open the engine: %v", err)
	}
	return engine
}

func closeEngine(t *testing.T, engine *storage.Engine) {
	t.Helper()
	if err := engine.Close(); err != nil {
		t.Fatalf("close the engine: %v", err)
	}
}

func commit(t *testing.T, engine *storage.Engine, uri artifact.URI, expected int64, content string) {
	t.Helper()
	change := artifact.Change{URI: uri, ExpectedRev: expected, Content: []byte(content)}
	if _, err := engine.Artifacts.Commit(t.Context(), change); err != nil {
		t.Fatalf("commit %q: %v", content, err)
	}
}

// segmentFile builds a segment as older versions wrote it.
type segmentFile struct{ data []byte }

func (f *segmentFile) add(t *testing.T, payload []byte) (offset, length int) {
	t.Helper()
	frame := append([]byte("EMSG"), 0, 0, 0, 0, 1, 0)
	frame = binary.BigEndian.AppendUint32(frame, uint32(len(payload)))
	body, err := packed.Pack(payload)
	if err != nil {
		t.Fatal(err)
	}
	frame = binary.BigEndian.AppendUint32(frame, uint32(len(body)))
	frame = append(frame, body...)
	binary.BigEndian.PutUint32(frame[4:], crc32.Checksum(frame[8:], crc32.MakeTable(crc32.Castagnoli)))
	offset = len(f.data)
	f.data = append(f.data, frame...)
	return offset, len(frame)
}

func (f *segmentFile) save(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "segments", "seg-000001.zst")
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, f.data, 0o600)); err != nil {
		t.Fatal(err)
	}
	return path
}

var plan = artifact.URI{Scope: "repo", RunID: "run1", Stage: "plan", Name: "plan"}

// oldStore is a store with one artifact, one stream chunk, one metric in a
// segment and one still queued, as an older version left it.
func oldStore(t *testing.T) (agentDir string, artifacts string) {
	t.Helper()
	agentDir = t.TempDir()
	dir := filepath.Dir(storage.StatePath(agentDir))
	engine := openEngine(t, agentDir)
	defer closeEngine(t, engine)
	commit(t, engine, plan, 0, "# first\n")
	files := map[string]*segmentFile{"": {}, "streams": {}, "metrics": {}}
	err := engine.DB.Update(t.Context(), func(tx *sql.Tx) error {
		var held []byte
		if err := tx.QueryRowContext(t.Context(), `SELECT payload FROM stream_index`).Scan(&held); err != nil {
			return err
		}
		record, err := packed.Unpack(nil, held)
		if err != nil {
			return err
		}
		offset, length := files[""].add(t, record)
		if _, err := tx.ExecContext(t.Context(), `UPDATE stream_index SET payload = NULL, segment_id = 1, offset = ?, length = ?`, offset, length); err != nil {
			return err
		}
		for stream, name := range map[string]string{"journal/test:a": "streams", "metrics:run1": "metrics"} {
			files[name].add(t, []byte("unused"))
			offset, length := files[name].add(t, []byte(name+" in a file"))
			if _, err := tx.ExecContext(t.Context(), `INSERT INTO stream_index (stream, seq, segment_id, offset, length, at) VALUES (?, 1, 1, ?, ?, 5)`, stream, offset, length); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(t.Context(), `INSERT INTO metric_tail (stream, at, line) VALUES ('metrics:run1', 6, 'metrics queued')`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	files["streams"].save(t, filepath.Join(dir, "streams"))
	files["metrics"].save(t, filepath.Join(dir, "metrics"))
	return agentDir, files[""].save(t, dir)
}

func payloads(t *testing.T, engine *storage.Engine, stream string) (out []string) {
	t.Helper()
	err := engine.DB.View(t.Context(), func(tx *sql.Tx) error {
		return packed.Each(t.Context(), tx, func(payload []byte, err error) error {
			out = append(out, string(payload))
			return err
		}, `SELECT payload FROM stream_index WHERE stream = ? ORDER BY seq`, stream)
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestOpeningMovesTheSegmentFilesOfAnOlderVersion(t *testing.T) {
	agentDir, _ := oldStore(t)
	for range 2 {
		engine := openEngine(t, agentDir)
		read, err := engine.Artifacts.Read(t.Context(), plan, 0)
		if err != nil || string(read.Content) != "# first\n" {
			t.Fatalf("artifact = %q, %v", read.Content, err)
		}
		if got := payloads(t, engine, "journal/test:a"); !slices.Equal(got, []string{"streams in a file"}) {
			t.Fatalf("stream = %q", got)
		}
		if got := payloads(t, engine, "metrics:run1"); !slices.Equal(got, []string{"metrics in a file", "metrics queued"}) {
			t.Fatalf("metrics = %q", got)
		}
		closeEngine(t, engine)
	}
	left, err := os.ReadDir(filepath.Dir(storage.StatePath(agentDir)))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range left {
		if entry.IsDir() {
			t.Errorf("%s is left behind", entry.Name())
		}
	}
}

func TestARecordThatCannotBeMovedKeepsTheFiles(t *testing.T) {
	agentDir, path := oldStore(t)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	engine := openEngine(t, agentDir)
	if _, err := engine.Artifacts.Read(t.Context(), plan, 0); !errors.Is(err, packed.ErrCorrupt) {
		t.Fatalf("read = %v, want ErrCorrupt", err)
	}
	if got := payloads(t, engine, "journal/test:a"); len(got) != 1 {
		t.Fatalf("stream = %q, want the readable records moved", got)
	}
	closeEngine(t, engine)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the file with the unread record: %v", err)
	}
	data[len(data)-1] ^= 1
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	engine = openEngine(t, agentDir)
	defer closeEngine(t, engine)
	if read, err := engine.Artifacts.Read(t.Context(), plan, 0); err != nil || string(read.Content) != "# first\n" {
		t.Fatalf("read = %q, %v; want a repaired file moved on the next open", read.Content, err)
	}
}
