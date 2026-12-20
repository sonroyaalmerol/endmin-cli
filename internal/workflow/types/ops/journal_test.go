package ops

import (
	"strings"
	"testing"
)

func TestTheHandoverNamesTheSystemsAndThePlans(t *testing.T) {
	done := &journal{targets: func() []string { return []string{"db01", "local"} }}
	if text := done.text(); text != "Systems worked on: db01, local." {
		t.Fatalf("handover = %q", text)
	}
	long := strings.Repeat("step output, ", 400) + "done"
	for i := range 8 {
		done.applied("Applied 1 of 1 steps of \"plan " + string(rune('a'+i)) + "\".\n" + long)
	}
	text := done.text()
	if !strings.Contains(text, `"plan a"`) || !strings.Contains(text, `"plan h"`) || strings.Count(text, "Change plan:") != 8 || strings.Count(text, long) != 8 {
		t.Fatalf("the handover keeps every plan whole:\n%s", text)
	}
}
