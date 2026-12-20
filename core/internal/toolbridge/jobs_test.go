package toolbridge

import (
	"fmt"
	"testing"
)

func TestJobTableKeepsOnlyRecentIssuedIDs(t *testing.T) {
	var table JobTable
	for i := range issuedMax + 1 {
		table.Add(NewJob(fmt.Sprintf("job-%d", i), "", nil))
	}
	if len(table.issued) > issuedMax || len(table.order) > issuedMax {
		t.Fatalf("issued ids kept %d in the map and %d in order, want at most %d", len(table.issued), len(table.order), issuedMax)
	}
	if newest := fmt.Sprintf("job-%d", issuedMax); !table.WasIssued(newest) {
		t.Fatalf("newest id %s is not issued", newest)
	}
	if table.WasIssued("job-0") {
		t.Fatalf("oldest id job-0 is still issued after %d newer ids", issuedMax)
	}
}

func TestJobTableKeepsARepeatedIDIssued(t *testing.T) {
	var table JobTable
	for range issuedMax + 1 {
		table.Add(NewJob("job-0", "", nil))
	}
	if !table.WasIssued("job-0") {
		t.Fatalf("job-0 is not issued after %d adds of the same id", issuedMax+1)
	}
	if len(table.order) != 1 {
		t.Fatalf("order holds %d entries for one id, want 1", len(table.order))
	}
}
