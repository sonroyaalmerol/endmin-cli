//go:build !acpcheck

package borrowcheck

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/raceflag"
)

func TestGuardDisabledIsFree(t *testing.T) {
	if raceflag.Enabled {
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
