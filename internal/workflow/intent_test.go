package workflow

import "testing"

func BenchmarkWorkflowIntent(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if !ShouldStartWorkflowWith("Please optimize the entire workflow across all packages", nil) {
			b.Fatal("expected a workflow")
		}
	}
}

func TestFollowUpReferences(t *testing.T) {
	for _, tc := range []struct {
		text          string
		back, goAhead bool
	}{
		{"all of that feels good. let's go ahead and resolve all that and actually implement all that.", true, false},
		{"please implement the recommendations", true, true},
		{"apply your suggestions please", true, true},
		{"go ahead with the recommendations", true, true},
		{"implement them all", true, true},
		{"fix the rest", true, false},
		{"resolve all risks", true, false},
		{"implement it", false, true},
		{"go ahead and implement it", false, true},
		{"looks good, go ahead", false, true},
		{"sounds good, let's do it", false, true},
		{"yes, do it", false, true},
		{"implement the plan", false, true},
		{"proceed", false, true},
		{"ok", false, false},
		{"thanks", false, false},
		{"go ahead and push", false, false},
		{"can you go ahead?", false, false},
		{"should we do it?", false, false},
		{"Refactor the scheduler to inject a clock and add deterministic tests.", false, false},
		{"add a cache for it", false, false},
	} {
		if got := RefersBack(tc.text); got != tc.back {
			t.Errorf("RefersBack(%q) = %v, want %v", tc.text, got, tc.back)
		}
		if got := IsGoAhead(tc.text); got != tc.goAhead {
			t.Errorf("IsGoAhead(%q) = %v, want %v", tc.text, got, tc.goAhead)
		}
	}
}
