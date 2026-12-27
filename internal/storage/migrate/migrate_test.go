package migrate_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/migrate"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const (
	putOp    = 1
	deleteOp = 2
	commitOp = 3
)

func kvRecord(op byte, bucket, key string, value []byte) []byte {
	payload := []byte{op}
	payload = binary.BigEndian.AppendUint16(payload, uint16(len(bucket)))
	payload = append(payload, bucket...)
	payload = binary.BigEndian.AppendUint32(payload, uint32(len(key)))
	payload = append(payload, key...)
	payload = append(payload, value...)
	record := binary.BigEndian.AppendUint32(nil, uint32(4+len(payload)))
	record = binary.BigEndian.AppendUint32(record, crc32.Checksum(payload, crc32.MakeTable(crc32.Castagnoli)))
	return append(record, payload...)
}

func committed(records ...[]byte) []byte {
	return append(bytes.Join(records, nil), kvRecord(commitOp, "", "", nil)...)
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func assertGone(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s should not exist after the migration, stat error: %v", path, err)
		}
	}
}

func settingsFixture() ([]byte, map[string]map[string][]byte) {
	secret := []byte{0, 1, 0xff, '\n', 0}
	data := committed(
		kvRecord(putOp, "meta", "migrated_v1", []byte("2024")),
		kvRecord(putOp, "values", "theme", []byte("dark")),
		kvRecord(putOp, "values", "empty", nil),
		kvRecord(putOp, "secrets", "provider/a", secret),
		kvRecord(putOp, "docs", "modelconfig", []byte(`{"a":1}`)),
	)
	return data, map[string]map[string][]byte{
		"meta":    {"migrated_v1": []byte("2024")},
		"values":  {"theme": []byte("dark"), "empty": {}},
		"secrets": {"provider/a": secret},
		"docs":    {"modelconfig": []byte(`{"a":1}`)},
	}
}

func readSettings(t *testing.T, path string) map[string]map[string][]byte {
	t.Helper()
	db, err := tier1.OpenSettingsSQLite(t.Context(), path, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string][]byte{}
	err = db.ViewTx(t.Context(), func(tx *tier1.Tx) error {
		for _, bucket := range []string{"meta", "values", "secrets", "docs"} {
			got[bucket] = map[string][]byte{}
			if err := tx.Scan(bucket, "", func(key string, value []byte) error {
				got[bucket][key] = append([]byte{}, value...)
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestReadLegacyKVAppliesCommittedPutsAndDeletes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	writeFile(t, path, append(
		committed(kvRecord(putOp, "a", "kept", []byte("1")), kvRecord(putOp, "a", "gone", []byte("2")), kvRecord(putOp, "b", "only", []byte("3"))),
		committed(kvRecord(putOp, "a", "kept", []byte("4")), kvRecord(deleteOp, "a", "gone", nil), kvRecord(deleteOp, "b", "only", nil))...))

	got, err := migrate.ReadLegacyKV(path)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string][]byte{"a": {"kept": []byte("4")}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q: later transactions overwrite and delete", got, want)
	}
}

func TestReadLegacyKVIgnoresATornOrUncommittedTail(t *testing.T) {
	whole := committed(kvRecord(putOp, "a", "k", []byte("1")))
	later := committed(kvRecord(putOp, "a", "k", []byte("2")))
	tails := map[string][]byte{
		"uncommitted":  kvRecord(putOp, "a", "k", []byte("2")),
		"torn header":  later[:5],
		"torn payload": later[:12],
	}
	for name, tail := range tails {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "memory.db")
			writeFile(t, path, append(slices.Clone(whole), tail...))

			got, err := migrate.ReadLegacyKV(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got["a"]["k"]) != "1" {
				t.Errorf("got %q, want 1: only whole transactions count", got["a"]["k"])
			}
		})
	}
}

func TestReadLegacyKVStopsAtARecordThatFailsItsChecksum(t *testing.T) {
	damaged := committed(kvRecord(putOp, "a", "second", []byte("2")))
	damaged[len(kvRecord(putOp, "a", "second", []byte("2")))-1] ^= 1
	path := filepath.Join(t.TempDir(), "memory.db")
	writeFile(t, path, append(committed(kvRecord(putOp, "a", "first", []byte("1"))), damaged...))

	got, err := migrate.ReadLegacyKV(path)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string][]byte{"a": {"first": []byte("1")}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q: a damaged record must not be applied", got, want)
	}
}

func TestIsLegacyKVAcceptsOnlyNonEmptyFilesThatAreNotSQLite(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "empty"), nil)
	writeFile(t, filepath.Join(dir, "sqlite"), []byte("SQLite format 3\x00rest"))
	writeFile(t, filepath.Join(dir, "kv"), committed())
	writeFile(t, filepath.Join(dir, "short"), []byte{0, 0})
	for name, want := range map[string]bool{"missing": false, "empty": false, "sqlite": false, "kv": true, "short": true} {
		got, err := migrate.IsLegacyKV(filepath.Join(dir, name))
		if err != nil || got != want {
			t.Errorf("IsLegacyKV(%s) = %v, %v; want %v", name, got, err, want)
		}
	}
}

func TestSettingsDBPreservesEveryBucketByteForByte(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.db")
	data, want := settingsFixture()
	writeFile(t, path, data)

	migrated, err := migrate.SettingsDB(t.Context(), path)
	if err != nil || !migrated {
		t.Fatalf("SettingsDB = %v, %v; want a migration", migrated, err)
	}
	assertGone(t, path+".bak", path+".lock", path+".migrating")
	if got := readSettings(t, path); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSettingsDBRecordsThatTheImportIsApplied(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.db")
	data, _ := settingsFixture()
	writeFile(t, path, data)
	if _, err := migrate.SettingsDB(t.Context(), path); err != nil {
		t.Fatal(err)
	}

	db, err := tier1.OpenSettingsSQLite(t.Context(), path, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	err = db.View(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM migrations WHERE schema = 'legacy:settings'").Scan(&count)
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("got %d legacy:settings rows, want 1: the import must be on record", count)
	}
}

func TestSettingsDBLeavesTheDatabaseReadableByTheOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no permission bits")
	}
	path := filepath.Join(t.TempDir(), "settings.db")
	data, _ := settingsFixture()
	writeFile(t, path, data)
	if _, err := migrate.SettingsDB(t.Context(), path); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode %o, want 600: the file holds secrets", info.Mode().Perm())
	}
}

func TestSettingsDBDoesNothingTheSecondTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.db")
	data, _ := settingsFixture()
	writeFile(t, path, data)
	if _, err := migrate.SettingsDB(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, path)

	migrated, err := migrate.SettingsDB(t.Context(), path)
	if err != nil || migrated {
		t.Fatalf("second SettingsDB = %v, %v; want no migration", migrated, err)
	}
	if !bytes.Equal(before, readFile(t, path)) {
		t.Error("the migrated database changed on the second call")
	}
}

func TestSettingsDBKeepsTheOriginalAndABackupWhenItFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.db")
	data := committed(kvRecord(putOp, "secrets", "s", []byte("x")), kvRecord(putOp, "unknown", "k", []byte("v")))
	writeFile(t, path, data)

	migrated, err := migrate.SettingsDB(t.Context(), path)
	if err == nil || migrated {
		t.Fatalf("SettingsDB = %v, %v; want a failure on a bucket it cannot store", migrated, err)
	}
	assertGone(t, path+".migrating")
	if !bytes.Equal(readFile(t, path), data) || !bytes.Equal(readFile(t, path+".bak"), data) {
		t.Error("the original and its backup must both hold the legacy bytes")
	}
}

func openState(t *testing.T) *tier1.DB {
	t.Helper()
	db, err := tier1.OpenSQLite(t.Context(), filepath.Join(t.TempDir(), "state.db"), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func into[R any](encode func(R) string) migrate.Destination[R] {
	next := 0
	return migrate.Destination[R]{
		Write: func(tx *sql.Tx, record R) error {
			next++
			_, err := tx.ExecContext(context.Background(), `INSERT INTO kv_state VALUES ('import', ?, ?, 0)`, strconv.Itoa(1000+next), []byte(encode(record)))
			return err
		},
		Count: func(tx *sql.Tx) (count int, err error) {
			err = tx.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM kv_state WHERE bucket = 'import'`).Scan(&count)
			return count, err
		},
	}
}

func lineText(line []byte) string { return string(line) }

func imported(t *testing.T, db *tier1.DB) []string {
	t.Helper()
	var got []string
	err := db.ViewTx(t.Context(), func(tx *tier1.Tx) error {
		return tx.Scan("import", "", func(_ string, value []byte) error {
			got = append(got, string(value))
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestKVImportsMoveEveryEntryAndRemoveTheLegacyFile(t *testing.T) {
	imports := map[string]func(context.Context, *tier1.DB, string, migrate.Destination[migrate.Entry]) (bool, error){
		"memory.db":         migrate.MemoryDB,
		"workflow-store.db": migrate.WorkflowStoreDB,
	}
	for name, run := range imports {
		t.Run(name, func(t *testing.T) {
			db := openState(t)
			path := filepath.Join(t.TempDir(), name)
			writeFile(t, path, committed(kvRecord(putOp, "b", "k", []byte("2")), kvRecord(putOp, "a", "k", []byte("1"))))

			done, err := run(t.Context(), db, path, into(func(e migrate.Entry) string { return e.Bucket + "/" + e.Key + "=" + string(e.Value) }))
			if err != nil || !done {
				t.Fatalf("import = %v, %v; want a migration", done, err)
			}
			assertGone(t, path, path+".lock")
			want := []string{"a/k=1", "b/k=2"}
			if got := imported(t, db); !slices.Equal(got, want) {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

func TestAnImportRunsOnceAndKeepsLegacyFilesThatAppearLater(t *testing.T) {
	db := openState(t)
	dir := filepath.Join(t.TempDir(), "metrics")
	writeFile(t, filepath.Join(dir, "2024-01-01.jsonl"), []byte("first\n"))
	if _, err := migrate.PartlogMetrics(t.Context(), db, dir, into(lineText)); err != nil {
		t.Fatal(err)
	}
	assertGone(t, dir, dir+".lock")
	late := filepath.Join(dir, "2024-01-02.jsonl")
	writeFile(t, late, []byte("late\n"))

	done, err := migrate.PartlogMetrics(t.Context(), db, dir, into(lineText))
	if err != nil || done {
		t.Fatalf("second import = %v, %v; want no migration", done, err)
	}
	assertGone(t, dir+".lock")
	if got := imported(t, db); !slices.Equal(got, []string{"first"}) {
		t.Errorf("got %q, want only the first import", got)
	}
	if string(readFile(t, late)) != "late\n" {
		t.Error("a file that was never imported must not be removed")
	}
}

func TestAnAppliedImportIgnoresALockAnotherProcessHolds(t *testing.T) {
	db := openState(t)
	dir := filepath.Join(t.TempDir(), "sessions")
	writeFile(t, filepath.Join(dir, "1_a.jsonl"), []byte("h\n"))
	if _, err := migrate.Sessions(t.Context(), db, dir, into(sessionText)); err != nil {
		t.Fatal(err)
	}
	late := filepath.Join(dir, "2_b.jsonl")
	writeFile(t, late, []byte("h\n"))
	unlock, err := fileio.TryLock(late + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unlock(); err != nil {
			t.Error(err)
		}
	})

	done, err := migrate.Sessions(t.Context(), db, dir, into(sessionText))
	if err != nil || done {
		t.Errorf("Sessions = %v, %v; want no migration and no lock attempt once applied", done, err)
	}
}

func TestAnImportThatFindsNothingLeavesNoLockFile(t *testing.T) {
	db := openState(t)
	dir := t.TempDir()

	done, err := migrate.PartlogMetrics(t.Context(), db, dir, into(lineText))
	if err != nil || done {
		t.Fatalf("PartlogMetrics = %v, %v; want no migration", done, err)
	}
	assertGone(t, dir+".lock")
}

func TestPartlogMetricsReportsADirectoryItCannotStat(t *testing.T) {
	db := openState(t)
	dir := filepath.Join(t.TempDir(), "metrics")
	writeFile(t, filepath.Join(dir, "2024-01-01.jsonl"), []byte("first\n"))
	if _, err := migrate.PartlogMetrics(t.Context(), db, dir, into(lineText)); err != nil {
		t.Fatal(err)
	}

	if _, err := migrate.PartlogMetrics(t.Context(), db, dir+"\x00", into(lineText)); err == nil {
		t.Error("got no error, want the stat failure: only a missing directory means nothing to import")
	}
}

func TestAnImportThatLosesRecordsKeepsTheSourceAndCanBeRetried(t *testing.T) {
	db := openState(t)
	path := filepath.Join(t.TempDir(), "metrics", "2024-01-01.jsonl")
	writeFile(t, path, []byte("a\nb\n"))
	lossy := into(lineText)
	lossy.Write = func(*sql.Tx, []byte) error { return nil }

	_, err := migrate.PartlogMetrics(t.Context(), db, filepath.Dir(path), lossy)
	if !errors.Is(err, migrate.ErrRecordCount) {
		t.Fatalf("got %v, want ErrRecordCount", err)
	}
	if string(readFile(t, path)) != "a\nb\n" {
		t.Error("a failed import must keep the legacy file")
	}
	done, err := migrate.PartlogMetrics(t.Context(), db, filepath.Dir(path), into(lineText))
	if err != nil || !done {
		t.Fatalf("retry = %v, %v; want a migration: a failure records no marker", done, err)
	}
}

func partBytes(t *testing.T, source string, blocks ...string) []byte {
	t.Helper()
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	type block struct {
		Offset int `json:"offset"`
		Size   int `json:"size"`
	}
	var out []byte
	var index []block
	for _, lines := range blocks {
		packed := encoder.EncodeAll([]byte(lines), nil)
		index = append(index, block{Offset: len(out), Size: len(packed)})
		out = append(out, packed...)
	}
	data, err := json.Marshal(struct {
		Source string  `json:"source"`
		Blocks []block `json:"blocks"`
	}{source, index})
	if err != nil {
		t.Fatal(err)
	}
	packed := encoder.EncodeAll(data, nil)
	out = append(out, packed...)
	out = binary.BigEndian.AppendUint32(out, uint32(len(packed)))
	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}
	return append(out, "EMPART01"...)
}

func partlogLines(t *testing.T, dir string) []string {
	t.Helper()
	var got []string
	if err := migrate.ReadLegacyPartlog(dir, func(line []byte) error {
		got = append(got, string(line))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestReadLegacyPartlogReadsPartsAndUnsealedLinesInDayOrder(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "2024-01-02.jsonl"), []byte("fresh\n"))
	writeFile(t, filepath.Join(dir, "2024-01-01.part"), partBytes(t, "other", "p1\np2\n", "p3\n"))
	writeFile(t, filepath.Join(dir, "2024-01-01.sealing"), []byte("sealing\n"))
	writeFile(t, filepath.Join(dir, "2024-01-01.merged"), []byte("p1\nsealing\n"))

	want := []string{"p1", "p2", "p3", "sealing", "fresh"}
	if got := partlogLines(t, dir); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReadLegacyPartlogSkipsASealingFileThePartAlreadyHolds(t *testing.T) {
	dir := t.TempDir()
	sealing := filepath.Join(dir, "2024-01-01.sealing")
	writeFile(t, sealing, []byte("once\n"))
	info, err := os.Stat(sealing)
	if err != nil {
		t.Fatal(err)
	}
	source := strconv.FormatInt(info.Size(), 10) + "-" + strconv.FormatInt(info.ModTime().UnixNano(), 10)
	writeFile(t, filepath.Join(dir, "2024-01-01.part"), partBytes(t, source, "once\n"))

	if got := partlogLines(t, dir); !slices.Equal(got, []string{"once"}) {
		t.Errorf("got %q, want the line once", got)
	}
}

func TestReadLegacyPartlogRejectsADamagedPart(t *testing.T) {
	dir := t.TempDir()
	part := partBytes(t, "", "line\n")
	writeFile(t, filepath.Join(dir, "2024-01-01.part"), part[:len(part)-1])

	err := migrate.ReadLegacyPartlog(dir, func([]byte) error { return nil })
	if !errors.Is(err, migrate.ErrCorrupt) {
		t.Errorf("got %v, want ErrCorrupt: a damaged part is not an empty one", err)
	}
}

func sessionText(s migrate.Session) string {
	return s.ID + ":" + string(bytes.Join(s.Lines, []byte("|")))
}

func TestSessionsImportPlainAndCompressedJournals(t *testing.T) {
	db := openState(t)
	dir := filepath.Join(t.TempDir(), "sessions")
	writeFile(t, filepath.Join(dir, "--p--", "1_plain.jsonl"), []byte("h\nb\ntorn"))
	writeFile(t, filepath.Join(dir, "--p--", "2_packed.jsonl.gz"), gzipped(t, []byte("z\n")))
	writeFile(t, filepath.Join(dir, "--p--", "3_both.jsonl"), []byte("original\n"))
	writeFile(t, filepath.Join(dir, "--p--", "3_both.jsonl.gz"), gzipped(t, []byte("cut short\n")))

	done, err := migrate.Sessions(t.Context(), db, dir, into(sessionText))
	if err != nil || !done {
		t.Fatalf("Sessions = %v, %v; want a migration", done, err)
	}
	assertGone(t, dir)
	want := []string{"plain:h|b", "packed:z", "both:original"}
	if got := imported(t, db); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSessionsRefuseToImportAJournalThatIsOpen(t *testing.T) {
	db := openState(t)
	journal := filepath.Join(t.TempDir(), "sessions", "--p--", "1_a.jsonl")
	writeFile(t, journal, []byte("h\n"))
	unlock, err := fileio.TryLock(journal + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unlock(); err != nil {
			t.Error(err)
		}
	})

	_, err = migrate.Sessions(t.Context(), db, filepath.Dir(filepath.Dir(journal)), into(sessionText))
	if !errors.Is(err, fileio.ErrLocked) {
		t.Fatalf("got %v, want ErrLocked: another process still writes the journal", err)
	}
	if string(readFile(t, journal)) != "h\n" {
		t.Error("an open journal must stay")
	}
}

func TestSessionsImportPrunesNestedDirectories(t *testing.T) {
	db := openState(t)
	dir := filepath.Join(t.TempDir(), "sessions")
	writeFile(t, filepath.Join(dir, "a", "b", "c", "1_deep.jsonl"), []byte("h\n"))

	done, err := migrate.Sessions(t.Context(), db, dir, into(sessionText))
	if err != nil || !done {
		t.Fatalf("Sessions = %v, %v; want a migration", done, err)
	}
	assertGone(t, dir)
}

func TestReadLegacySessionsReturnsWholeLinesByID(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "--p--", "1_plain.jsonl"), []byte("h\n\nb\ntorn"))
	writeFile(t, filepath.Join(dir, "--p--", "2_packed.jsonl.gz"), gzipped(t, []byte("z\n")))

	var got []string
	err := migrate.ReadLegacySessions(dir, func(id string, lines [][]byte) error {
		got = append(got, sessionText(migrate.Session{ID: id, Lines: lines}))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"plain:h|b", "packed:z"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q: blank and torn lines are not records", got, want)
	}
}

func TestReadLegacyRunsReturnsPlainAndCompressedFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "r1", "meta.cbor"), []byte("m1"))
	writeFile(t, filepath.Join(dir, "r1", "events.cbor"), []byte("e1"))
	writeFile(t, filepath.Join(dir, "r2", "meta.cbor.gz"), gzipped(t, []byte("m2")))
	writeFile(t, filepath.Join(dir, "r2", "events.cbor.gz"), gzipped(t, []byte("e2")))

	var got []string
	err := migrate.ReadLegacyRuns(dir, func(id string, meta, events []byte) error {
		got = append(got, id+":"+string(meta)+":"+string(events))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"r1:m1:e1", "r2:m2:e2"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRunsImportMetaAndPlainOrCompressedEventsUnchanged(t *testing.T) {
	db := openState(t)
	dir := filepath.Join(t.TempDir(), "runs")
	meta, err := cbor.Marshal(struct{ ID string }{"r1"})
	if err != nil {
		t.Fatal(err)
	}
	events, err := cbor.Marshal(struct {
		Type string
		Seq  int
	}{"chunk", 1})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "r1", "meta.cbor"), meta)
	writeFile(t, filepath.Join(dir, "r1", "events.cbor"), events)
	writeFile(t, filepath.Join(dir, "r2", "meta.cbor"), meta)
	writeFile(t, filepath.Join(dir, "r2", "events.cbor.gz"), gzipped(t, events))
	writeFile(t, filepath.Join(dir, "r3", "unrelated"), []byte("keep"))
	writeFile(t, filepath.Join(dir, "r4", "meta.cbor.gz"), gzipped(t, meta))
	writeFile(t, filepath.Join(dir, "r4", "events.cbor"), events)

	done, err := migrate.Runs(t.Context(), db, dir, into(func(r migrate.Run) string { return r.ID + string(r.Meta) + string(r.Events) }))
	if err != nil || !done {
		t.Fatalf("Runs = %v, %v; want a migration", done, err)
	}
	assertGone(t, filepath.Join(dir, "r1"), filepath.Join(dir, "r2"), filepath.Join(dir, "r4"))
	want := []string{"r1" + string(meta) + string(events), "r2" + string(meta) + string(events), "r4" + string(meta) + string(events)}
	if got := imported(t, db); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if string(readFile(t, filepath.Join(dir, "r3", "unrelated"))) != "keep" {
		t.Error("files that are no run data must stay")
	}
}

func TestImportsDoNothingWithoutLegacyData(t *testing.T) {
	db := openState(t)
	missing := filepath.Join(t.TempDir(), "absent")

	memory, memoryErr := migrate.MemoryDB(t.Context(), db, missing, into(func(migrate.Entry) string { return "" }))
	metrics, metricsErr := migrate.PartlogMetrics(t.Context(), db, missing, into(lineText))
	sessions, sessionsErr := migrate.Sessions(t.Context(), db, missing, into(sessionText))
	runs, runsErr := migrate.Runs(t.Context(), db, missing, into(func(migrate.Run) string { return "" }))

	if err := errors.Join(memoryErr, metricsErr, sessionsErr, runsErr); err != nil {
		t.Fatal(err)
	}
	if memory || metrics || sessions || runs {
		t.Errorf("migrated memory=%v metrics=%v sessions=%v runs=%v, want none", memory, metrics, sessions, runs)
	}
	assertGone(t, missing, missing+".lock")
}
