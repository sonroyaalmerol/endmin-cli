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
	for i := range keptPlans + 2 {
		done.applied("Applied 1 of 1 steps of \"plan " + string(rune('a'+i)) + "\".")
	}
	text := done.text()
	if strings.Contains(text, `"plan a"`) || !strings.Contains(text, `"plan h"`) || strings.Count(text, "Change plan:") != keptPlans {
		t.Fatalf("the handover keeps the newest %d plans:\n%s", keptPlans, text)
	}
}
