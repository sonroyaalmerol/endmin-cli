package workflow

import (
	"testing"
)

func TestNextStepInResearchWithoutDiscoverWorker(t *testing.T) {
	got := NextStep("grep_search", StageResearch, []string{"read", "ls"})
	if got != NextResearchOutside {
		t.Fatalf("research next step = %q, want %q", got, NextResearchOutside)
	}
	if got == NextResearchHandoff {
		t.Fatalf("research next step %q points at the research handoff", got)
	}
	withWorker := NextStep("grep_search", StageResearch, []string{"read", "discover_worker"})
	if withWorker != NextDiscover {
		t.Fatalf("research next step with discover_worker = %q, want %q", withWorker, NextDiscover)
	}
	design := NextStep("grep_search", StageDesign, []string{"read"})
	if design != NextResearchHandoff {
		t.Fatalf("design next step = %q, want %q", design, NextResearchHandoff)
	}
}
