package agent

import (
	"reflect"
	"strings"
	"testing"
)

func referenceSliceLines(content string, line, limit *int) string {
	lines := strings.Split(content, "\n")
	start := 0
	if line != nil && *line > 1 {
		start = *line - 1
	}
	if start > len(lines) {
		start = len(lines)
	}
	end := len(lines)
	if limit != nil && *limit >= 0 && start+*limit < end {
		end = start + *limit
	}
	return strings.Join(lines[start:end], "\n")
}

func intPtr(v int) *int {
	return &v
}

func TestSliceLinesMatchesSplitJoin(t *testing.T) {
	contents := []string{
		"",
		"a",
		"a\n",
		"a\nb",
		"a\nb\n",
		"a\nb\nc\n",
		"a\nb\nc",
		"\n\n\n",
		"one\r\ntwo\r\nthree",
		strings.Repeat("line\n", 40),
	}
	lines := []*int{nil, intPtr(-3), intPtr(-1), intPtr(0), intPtr(1), intPtr(2), intPtr(3), intPtr(4), intPtr(5), intPtr(41), intPtr(1000)}
	limits := []*int{nil, intPtr(-5), intPtr(-1), intPtr(0), intPtr(1), intPtr(2), intPtr(3), intPtr(4), intPtr(1000)}
	for _, content := range contents {
		for _, line := range lines {
			for _, limit := range limits {
				want := referenceSliceLines(content, line, limit)
				got := sliceLines(content, line, limit)
				if got != want {
					t.Fatalf("content=%q line=%v limit=%v got=%q want=%q", content, showPtr(line), showPtr(limit), got, want)
				}
				if len(want) > 0 && len(got) > 0 {
					if got[0] != want[0] || got[len(got)-1] != want[len(want)-1] {
						t.Fatalf("content=%q line=%v limit=%v boundaries differ", content, showPtr(line), showPtr(limit))
					}
				}
			}
		}
	}
}

func TestSliceLinesSharesContent(t *testing.T) {
	content := "alpha\nbeta\ngamma\n"
	start, limit := 2, 1
	if got := sliceLines(content, &start, &limit); got != "beta" {
		t.Fatalf("got = %q", got)
	}
	limit = 1
	got := sliceLines(content, nil, &limit)
	if got != "alpha" {
		t.Fatalf("got = %q", got)
	}
	if reflect.ValueOf(got).Pointer() != reflect.ValueOf(content).Pointer() {
		t.Fatal("line slice does not share the content buffer")
	}
}

func showPtr(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}
