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
