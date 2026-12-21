package partlog

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

var first = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func testKey(line []byte) (string, time.Time) {
	parts := strings.SplitN(string(line), " ", 3)
	at, err := time.Parse(time.RFC3339, parts[0])
	if err != nil || len(parts) < 2 {
		return "", time.Time{}
	}
	return parts[1], at
}

func line(at time.Time, stream, text string) string {
	return at.Format(time.RFC3339) + " " + stream + " " + text
}

func add(t testing.TB, l Log, at time.Time, stream, text string) {
	t.Helper()
	if err := l.Append(at, []byte(line(at, stream, text)+"\n")); err != nil {
		t.Fatal(err)
	}
}

func read(t testing.TB, l Log, q Query) []string {
	t.Helper()
	var out []string
	if err := l.Read(q, func(line []byte) error { out = append(out, string(line)); return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSealingChangesNothingThatIsRead(t *testing.T) {
	l := New(t.TempDir()+"/log", testKey)
	if got := read(t, l, Query{}); got != nil {
		t.Fatalf("an empty log has %q", got)
	}
	long := strings.Repeat("x", 3*blockSize)
	for i := range 40 { // two days
		add(t, l, first.Add(time.Duration(i)*time.Hour), fmt.Sprintf("run-%d", i%3), fmt.Sprintf("%d %s", i, long[:i*i*100]))
	}
	add(t, l, first, "run-1", long)
	queries := []Query{{}, {Stream: "run-1"}, {Stream: "run-9"}, {Since: first.Add(30 * time.Hour)}, {Stream: "run-2", Since: first.Add(10 * time.Hour)}}
	want := make([][]string, len(queries))
	for i, q := range queries {
		want[i] = read(t, l, q)
		slices.Sort(want[i])
	}
	if len(want[0]) != 41 || len(want[1]) != 14 || len(want[2]) != 0 || len(want[3]) != 10 {
		t.Fatalf("read %d, %d, %d and %d records", len(want[0]), len(want[1]), len(want[2]), len(want[3]))
	}
	check := func(when string) {
		t.Helper()
		for i, q := range queries {
			got := read(t, l, q)
			slices.Sort(got)
			if !slices.Equal(got, want[i]) {
				t.Fatalf("%s: %+v gives %d records, want %d", when, q, len(got), len(want[i]))
			}
		}
	}
	if err := l.Seal(first.Add(24*time.Hour + lateness)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(l.path("2026-12-01", freshSuffix)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the first day is not sealed: %v", err)
	}
	if _, err := os.Stat(l.path("2026-12-02", freshSuffix)); err != nil {
		t.Fatalf("the second day is sealed early: %v", err)
	}
	check("sealed")

	// A record that is late joins the part.
	add(t, l, first.Add(time.Hour), "run-9", "late")
	late := line(first.Add(time.Hour), "run-9", "late")
	want[0], want[2] = append(want[0], late), []string{late}
	slices.Sort(want[0])
	check("late")
	if err := l.Seal(first.Add(72 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	check("sealed again")
}

func TestSealingCutOffDoublesNothing(t *testing.T) {
	l := New(t.TempDir()+"/log", testKey)
	add(t, l, first, "run-1", "one")
	fresh, sealing := l.path("2026-12-01", freshSuffix), l.path("2026-12-01", sealingSuffix)
	later := first.Add(72 * time.Hour)
	for _, partMade := range []bool{false, true} {
		if err := os.Rename(fresh, sealing); err != nil {
			t.Fatal(err)
		}
		if partMade {
			id, err := sourceID(sealing)
			if err != nil {
				t.Fatal(err)
			}
			if err := l.writePart(l.path("2026-12-01", partSuffix), sealing, id); err != nil {
				t.Fatal(err)
			}
		}
		if got := read(t, l, Query{}); len(got) != 1 {
			t.Fatalf("part made %v: cut off it reads %q", partMade, got)
		}
		if err := l.Seal(later); err != nil {
			t.Fatal(err)
		}
		if got := read(t, l, Query{}); len(got) != 1 {
			t.Fatalf("part made %v: sealed it reads %q", partMade, got)
		}
		if _, err := l.Prune(later); err != nil {
			t.Fatal(err)
		}
		add(t, l, first, "run-1", "one")
	}
}

func TestPruneDropsWholeDays(t *testing.T) {
	l := New(t.TempDir()+"/log", testKey)
	for i := range 6 {
		add(t, l, first.Add(time.Duration(i)*12*time.Hour), "run-1", "x")
	}
	if err := l.Seal(first.Add(26 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if removed, err := l.Prune(first.Add(60 * time.Hour)); err != nil || removed != 4 {
		t.Fatalf("pruned %d, %v; want the four of the two days that are over", removed, err)
	}
	if got := read(t, l, Query{}); len(got) != 2 {
		t.Fatalf("left %q", got)
	}
}

func TestADamagedPartIsNotReadAsEmpty(t *testing.T) {
	l := New(t.TempDir()+"/log", testKey)
	add(t, l, first, "run-1", "one")
	if err := l.Seal(first.Add(72 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	path := l.path("2026-12-01", partSuffix)
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, damaged := range [][]byte{nil, whole[:len(whole)-1], append([]byte{0, 0, 0, 0, 0, 0}, whole[6:]...)} {
		if err := os.WriteFile(path, damaged, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := l.Read(Query{}, func([]byte) error { return nil }); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("%d of %d bytes read with %v", len(damaged), len(whole), err)
		}
	}
}

func benchLog(b *testing.B) Log {
	b.Helper()
	l := New(b.TempDir()+"/log", testKey)
	var lines []byte
	for i := range 30000 {
		lines = append(lines, line(first.Add(time.Duration(i)*time.Second), fmt.Sprintf("run-%02d", i/1000), fmt.Sprintf(`{"kind":"call","promptTokens":%d,"model":"claude-opus-5-5"}`, i*7))+"\n"...)
	}
	if err := l.Append(first, lines); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	return l
}

func BenchmarkAppend(b *testing.B) {
	l := benchLog(b)
	record := []byte(line(first, "run-01", "x") + "\n")
	for b.Loop() {
		if err := l.Append(first, record); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReadStream(b *testing.B) {
	l := benchLog(b)
	if err := l.Seal(first.Add(72 * time.Hour)); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		rows := 0
		if err := l.Read(Query{Stream: "run-07"}, func([]byte) error { rows++; return nil }); err != nil || rows != 1000 {
			b.Fatal(rows, err)
		}
	}
}
