package endmin

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

func TestFastParseStatusZ(t *testing.T) {
	out := " M a.txt\x00R  new\tname.txt\x00old\nname.txt\x00A  café \"quoted\".txt\x00?? quote\"file.txt\x00"
	entries := fastParseStatusZ(out)
	want := []fastStatusEntry{
		{code: " M", path: "a.txt"},
		{code: "R ", path: "new\tname.txt", orig: "old\nname.txt"},
		{code: "A ", path: "café \"quoted\".txt"},
		{code: "??", path: "quote\"file.txt"},
	}
	if !slices.Equal(entries, want) {
		t.Fatalf("fastParseStatusZ = %#v, want %#v", entries, want)
	}
	if got := fastUntrackedPaths(entries); !slices.Equal(got, []string{"quote\"file.txt"}) {
		t.Fatalf("fastUntrackedPaths = %v", got)
	}
	if got := fastNewUntracked(entries, []string{"quote\"file.txt"}); len(got) != 0 {
		t.Fatalf("fastNewUntracked = %v, want none", got)
	}
}

func TestFastParseNameStatusZ(t *testing.T) {
	out := "M\x00a.txt\x00R100\x00old\tname.txt\x00new\nname.txt\x00A\x00café \"quoted\".txt\x00"
	entries := fastParseNameStatusZ(out)
	want := []fastStatusEntry{
		{code: "M", path: "a.txt"},
		{code: "R100", path: "new\nname.txt", orig: "old\tname.txt"},
		{code: "A", path: "café \"quoted\".txt"},
	}
	if !slices.Equal(entries, want) {
		t.Fatalf("fastParseNameStatusZ = %#v, want %#v", entries, want)
	}
}

func TestFastRenderEntryQuotesControlCharacters(t *testing.T) {
	entries := []fastStatusEntry{
		{code: "M", path: "plain.txt"},
		{code: "R100", path: "new\nname.txt", orig: "old\tname.txt"},
		{code: "M", path: "café.txt"},
	}
	lines := fastRenderEntries(entries)
	want := []string{
		"M\tplain.txt",
		"R100\t" + strconv.Quote("old\tname.txt") + " -> " + strconv.Quote("new\nname.txt"),
		"M\tcafé.txt",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("fastRenderEntries = %#v, want %#v", lines, want)
	}
}

func TestFastWindowDiffAndApply(t *testing.T) {
	window := fastWindows{Fingerprints: map[string]string{"edit.go": "a", "gone.go": "b"}, Open: fastWindowShell}
	next := fastSnapshotData{Fingerprints: map[string]string{"edit.go": "c", "new.go": "d"}}
	fastWindowApply(&window, next, fastWindowImplement)
	if got := window.Changed["edit.go"]; !slices.Equal(got, []string{fastWindowShell}) {
		t.Fatalf("edit.go windows = %v", got)
	}
	if got := window.Changed["gone.go"]; !slices.Equal(got, []string{fastWindowShell}) {
		t.Fatalf("gone.go windows = %v", got)
	}
	if got := window.Changed["new.go"]; !slices.Equal(got, []string{fastWindowShell}) {
		t.Fatalf("new.go windows = %v", got)
	}
	if window.Open != fastWindowImplement {
		t.Fatalf("open = %q, want %q", window.Open, fastWindowImplement)
	}
	fastWindowApply(&window, next, fastWindowIdle)
	if got := window.Changed["edit.go"]; !slices.Equal(got, []string{fastWindowShell}) {
		t.Fatalf("edit.go windows after an unchanged snapshot = %v", got)
	}
}

func TestFastWindowApplyIgnoresTruncatedAbsences(t *testing.T) {
	window := fastWindows{Fingerprints: map[string]string{"a.go": "a"}, Truncated: true, Open: fastWindowShell}
	next := fastSnapshotData{Fingerprints: map[string]string{"b.go": "b"}, Truncated: true}
	fastWindowApply(&window, next, fastWindowIdle)
	if len(window.Changed) != 0 {
		t.Fatalf("truncated snapshots changed %v, want none", window.Changed)
	}
	if !window.Truncated {
		t.Fatal("window truncation was not carried forward")
	}
	next = fastSnapshotData{Fingerprints: map[string]string{"b.go": "b"}}
	fastWindowApply(&window, next, fastWindowIdle)
	if len(window.Changed) != 0 {
		t.Fatalf("a complete snapshot after a truncated one changed %v, want none", window.Changed)
	}
	if window.Truncated {
		t.Fatal("window truncation was not cleared")
	}
	window.Open = fastWindowShell
	next = fastSnapshotData{Fingerprints: map[string]string{"b.go": "b", "c.go": "c"}}
	fastWindowApply(&window, next, fastWindowIdle)
	if got := window.Changed["c.go"]; !slices.Equal(got, []string{fastWindowShell}) {
		t.Fatalf("c.go windows = %v, want the shell window once both snapshots are complete", got)
	}
}

func TestFastSnapshotFileReusesAnUnchangedStatKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "retry.go")
	if err := os.WriteFile(path, []byte("package retry\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hash, ok := fastHashFile(path)
	if !ok {
		t.Fatal("hash failed")
	}
	if err := os.WriteFile(path, []byte("package other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sameInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	statKey := fmt.Sprintf("size:%d:%d", sameInfo.Size(), sameInfo.ModTime().UnixNano())
	previous := fastWindows{Fingerprints: map[string]string{"retry.go": hash}, Stats: map[string]string{"retry.go": statKey}}
	fingerprint, _ := fastSnapshotFile(path, "retry.go", previous, sameInfo)
	if fingerprint != hash {
		t.Fatalf("fingerprint = %q, want the reused %q", fingerprint, hash)
	}
	changed := previous
	changed.Stats = map[string]string{"retry.go": "size:1:1"}
	fingerprint, _ = fastSnapshotFile(path, "retry.go", changed, sameInfo)
	if fingerprint == hash {
		t.Fatalf("fingerprint = %q, want a fresh hash after the stat key changed", fingerprint)
	}
}

func TestFastAttributorEditAndQuietWindowsMix(t *testing.T) {
	attrib := fastAttributor{
		touched: map[string]bool{"mixed.go": true},
		windows: map[string][]string{"mixed.go": {fastWindowEdit, fastWindowIdle}},
	}
	got := attrib.label("mixed.go")
	if got != " (mixed: changed by the run and while the agent was idle; confirm before reverting)" {
		t.Fatalf("label = %q, want the mixed label", got)
	}
}
