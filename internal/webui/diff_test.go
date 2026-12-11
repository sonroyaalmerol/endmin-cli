package webui

import (
	"strings"
	"testing"
)

func TestDiffLinesAddedOnly(t *testing.T) {
	lines := diffLines(nil, "a\nb\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %d, want 2", len(lines))
	}
	for i, line := range lines {
		if line.Op != diffAdd {
			t.Fatalf("line %d op = %q, want add", i, line.Op)
		}
		if line.New != i+1 {
			t.Fatalf("line %d number = %d, want %d", i, line.New, i+1)
		}
	}
	if lines[0].Text != "a" || lines[1].Text != "b" {
		t.Fatalf("unexpected text %+v", lines)
	}
}

func TestDiffLinesModify(t *testing.T) {
	old := "a\nb\nc\n"
	lines := diffLines(&old, "a\nB\nc\n")
	var added, removed, context int
	for _, line := range lines {
		switch line.Op {
		case diffAdd:
			added++
			if line.Text != "B" {
				t.Fatalf("added text = %q, want B", line.Text)
			}
		case diffDel:
			removed++
			if line.Text != "b" {
				t.Fatalf("removed text = %q, want b", line.Text)
			}
		case diffContext:
			context++
		default:
			t.Fatalf("unknown op %q", line.Op)
		}
	}
	if added != 1 || removed != 1 || context != 2 {
		t.Fatalf("add/del/ctx = %d/%d/%d, want 1/1/2", added, removed, context)
	}
}

func TestDiffLinesCapFallback(t *testing.T) {
	old := strings.Repeat("x\n", diffCellCap+1)
	lines := diffLines(&old, "y\n")
	removed := 0
	added := 0
	for _, line := range lines {
		switch line.Op {
		case diffDel:
			removed++
		case diffAdd:
			added++
		}
	}
	if removed != diffCellCap+1 || added != 1 {
		t.Fatalf("removed/added = %d/%d, want %d/1", removed, added, diffCellCap+1)
	}
}

func TestDiffLinesEmptyInputs(t *testing.T) {
	empty := ""
	if lines := diffLines(&empty, ""); len(lines) != 0 {
		t.Fatalf("lines = %d, want 0", len(lines))
	}
	if lines := diffLines(nil, ""); len(lines) != 0 {
		t.Fatalf("lines = %d, want 0", len(lines))
	}
}
