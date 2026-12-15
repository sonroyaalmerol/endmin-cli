//go:build !acpcheck

package base

import (
	"testing"
)

func TestGuardDisabledIsFree(t *testing.T) {
	if RaceEnabled {
		t.Skip("allocation counts are unreliable under -race")
	}
	data := []byte(`{"a":1}`)
	done := BorrowGuard("params", data)
	allocs := testing.AllocsPerRun(100, func() {
		BorrowGuard("params", data)()
	})
	if allocs != 0 {
		t.Fatalf("Guard allocations = %v, want 0", allocs)
	}
	data[1] = 'b'
	done()
}
