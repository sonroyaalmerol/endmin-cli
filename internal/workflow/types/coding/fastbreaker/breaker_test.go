package fastbreaker

import (
	"slices"
	"strconv"
	"testing"
)

func TestFastUntrackedEntries(t *testing.T) {
	entries := []fastStatusEntry{
		{code: " M", path: "a.txt"},
		{code: "R ", path: "new\tname.txt", orig: "old\nname.txt"},
		{code: "??", path: "quote\"file.txt"},
	}
	if got := fastUntrackedPaths(entries); !slices.Equal(got, []string{"quote\"file.txt"}) {
		t.Fatalf("fastUntrackedPaths = %v", got)
	}
	if got := fastNewUntracked(entries, []string{"quote\"file.txt"}); len(got) != 0 {
		t.Fatalf("fastNewUntracked = %v, want none", got)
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
