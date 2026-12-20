package checks

import "testing"

func TestClippingKeepsLateFailure(t *testing.T) {
	r := Result{Tests: make([]TestResult, MaxCheckEntries+1)}
	r.Tests[MaxCheckEntries] = TestResult{Name: "last", Action: "fail"}
	clipResult(&r)
	if !r.Truncated || len(r.Tests) != MaxCheckEntries || r.Tests[0].Name != "last" {
		t.Fatal("lost late failure")
	}
}
