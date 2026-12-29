package tooldef

import (
	"fmt"
	"strings"
	"testing"
)

func TestUnreadNoteCountsWhatItDoesNotName(t *testing.T) {
	if got := UnreadNote(nil); got != "" {
		t.Fatalf("note of nothing = %q", got)
	}
	if got := UnreadNote([]string{"b.out", "a.bat", "b.out"}); !strings.HasSuffix(got, `: "a.bat", "b.out"`) {
		t.Fatalf("note = %q, want each name once, in order", got)
	}
	var names []string
	for i := range unreadLimit + 3 {
		names = append(names, fmt.Sprintf("%03d.bat", i))
	}
	got := UnreadNote(names)
	if strings.Count(got, ".bat") != unreadLimit || !strings.HasSuffix(got, "and 3 more") {
		t.Fatalf("note = %q, want %d names and 3 more counted", got, unreadLimit)
	}
}
