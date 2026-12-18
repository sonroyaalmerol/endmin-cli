package toolloop

import "testing"

func TestPlainQueryDropsOperators(t *testing.T) {
	got := plainQuery(`"NimbleMarkets/ntcharts" "v2" OR "bubbletea/v2" OR "charm.land" site:github.com -old`)
	if want := "NimbleMarkets/ntcharts v2 bubbletea/v2 charm.land"; got != want {
		t.Fatalf("plainQuery = %q, want %q", got, want)
	}
}
