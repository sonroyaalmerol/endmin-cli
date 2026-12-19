//go:build !acpcheck

package borrow

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

func TestGuardDisabledIsFree(t *testing.T) {
	if base.RaceEnabled {
		t.Skip("allocation counts are unreliable under -race")
	}
	data := []byte(`{"a":1}`)
	done := Guard("params", data)
	allocs := testing.AllocsPerRun(100, func() {
		Guard("params", data)()
	})
	if allocs != 0 {
		t.Fatalf("Guard allocations = %v, want 0", allocs)
	}
	data[1] = 'b'
	done()
}
