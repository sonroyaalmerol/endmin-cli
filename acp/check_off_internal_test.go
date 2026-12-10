//go:build !acpcheck

package acp

import (
	"testing"
)

func TestGuardBorrowedDisabledIsFree(t *testing.T) {
	skipUnderRace(t)
	data := []byte(`{"a":1}`)
	done := guardBorrowed("params", data)
	allocs := testing.AllocsPerRun(100, func() {
		guardBorrowed("params", data)()
	})
	if allocs != 0 {
		t.Fatalf("guardBorrowed allocations = %v, want 0", allocs)
	}
	data[1] = 'b'
	done()
}
