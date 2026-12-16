package housekeep_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/housekeep"
)

const day = 24 * time.Hour

func write(t testing.TB, path, text string, at time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, entry := range entries {
		out = append(out, entry.Name())
	}
	return out
}

func TestSweepCompressesThenDeletes(t *testing.T) {
	dir, now := t.TempDir(), time.Now()
	text := strings.Repeat("a line of a log\n", 500)
	write(t, filepath.Join(dir, "fresh.log"), text, now)
	write(t, filepath.Join(dir, "old.log"), text, now.Add(-2*day))
	write(t, filepath.Join(dir, "ancient.log"), text, now.Add(-40*day))
	write(t, filepath.Join(dir, "other.txt"), text, now.Add(-40*day))
	if err := os.Mkdir(filepath.Join(dir, "dir.log"), 0o700); err != nil {
		t.Fatal(err)
	}
	rule := housekeep.Rule{Dir: dir, Pattern: "*.log", Compress: day, Keep: 30 * day}
	freed, err := housekeep.Sweep(t.Context(), now, rule, housekeep.Rule{Dir: filepath.Join(dir, "missing"), Pattern: "*"})
	if err != nil {
		t.Fatal(err)
	}
	if freed.Removed != 1 || freed.Compressed != 1 || freed.Bytes <= int64(len(text)) {
		t.Fatalf("freed = %+v", freed)
	}
	if got := names(t, dir); !slices.Equal(got, []string{"dir.log", "fresh.log", "old.log.gz", "other.txt"}) {
		t.Fatalf("files = %v", got)
	}
	data, err := housekeep.ReadFile(filepath.Join(dir, "old.log.gz"))
	if err != nil || string(data) != text {
		t.Fatalf("read back %d bytes, %v", len(data), err)
	}
	// The compressed file keeps its age, so it is deleted in its turn.
	if freed, err := housekeep.Sweep(t.Context(), now.Add(29*day), rule); err != nil || freed.Removed != 1 {
		t.Fatalf("later: %+v, %v", freed, err)
	}
}

func TestZeroKeepsForEver(t *testing.T) {
	dir, now := t.TempDir(), time.Now()
	write(t, filepath.Join(dir, "a.log"), "x", now.Add(-5000*day))
	freed, err := housekeep.Sweep(t.Context(), now, housekeep.Rule{Dir: dir, Pattern: "*.log"})
	if err != nil || freed != (housekeep.Freed{}) {
		t.Fatalf("freed = %+v, %v", freed, err)
	}
}

func TestCompressKeepsTheNoteAndUnpacks(t *testing.T) {
	path, at := filepath.Join(t.TempDir(), "a.jsonl"), time.Now().Add(-day).Truncate(time.Second)
	for _, text := range []string{"", strings.Repeat("é{}\n", 9000)} {
		write(t, path, text, at)
		if _, err := housekeep.Compress(path, []byte("título")); err != nil {
			t.Fatal(err)
		}
		in, err := housekeep.Open(path + housekeep.Suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := in.Close(); err != nil {
			t.Fatal(err)
		}
		if string(in.Note) != "título" {
			t.Fatalf("note = %q", in.Note)
		}
		if info, err := os.Stat(path + housekeep.Suffix); err != nil || !info.ModTime().Equal(at) {
			t.Fatalf("time = %v, %v", info, err)
		}
		plain, err := housekeep.Unpack(path + housekeep.Suffix)
		if err != nil || plain != path {
			t.Fatalf("unpack = %q, %v", plain, err)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != text {
			t.Fatalf("unpacked %d bytes, %v", len(data), err)
		}
	}
}

func TestADamagedFileIsAnErrorNotACrash(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string][]byte{"empty.gz": nil, "short.gz": {1, 2}, "text.gz": bytes.Repeat([]byte("no"), 50)} {
		path := filepath.Join(dir, name)
		write(t, path, string(data), time.Now())
		if _, err := housekeep.ReadFile(path); err == nil {
			t.Errorf("%s was read", name)
		}
	}
	path := filepath.Join(dir, "cut.log")
	write(t, path, strings.Repeat("some text ", 5000), time.Now())
	if _, err := housekeep.Compress(path, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path+housekeep.Suffix, 60); err != nil {
		t.Fatal(err)
	}
	if _, err := housekeep.ReadFile(path + housekeep.Suffix); err == nil {
		t.Error("a cut file was read")
	}
}

func TestRotate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "endmin-cli.log")
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := housekeep.Rotate(path, 5, now); err != nil {
		t.Fatal(err)
	}
	write(t, path, "12345", now)
	if err := housekeep.Rotate(path, 5, now); err != nil || len(names(t, dir)) != 1 {
		t.Fatalf("rotated a small log: %v", err)
	}
	write(t, path, "123456", now)
	if err := housekeep.Rotate(path, 5, now); err != nil {
		t.Fatal(err)
	}
	if got := names(t, dir); !slices.Equal(got, []string{"endmin-cli-20260102T030405.log"}) {
		t.Fatalf("files = %v", got)
	}
}

func BenchmarkReadCompressed(b *testing.B) {
	path := filepath.Join(b.TempDir(), "a.log")
	write(b, path, strings.Repeat(`{"type":"block","block":{"text":"a line of a session"}}`+"\n", 20000), time.Now())
	if _, err := housekeep.Compress(path, nil); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := housekeep.ReadFile(path + housekeep.Suffix); err != nil {
			b.Fatal(err)
		}
	}
}
