package idgen_test

import (
	"encoding/hex"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/idgen"
)

func TestRandomHex(t *testing.T) {
	tests := []struct {
		name   string
		nbytes int
	}{
		{name: "run id", nbytes: 8},
		{name: "bridge token", nbytes: 16},
		{name: "single byte", nbytes: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := idgen.RandomHex(tt.nbytes)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != tt.nbytes*2 {
				t.Fatalf("length = %d, want %d", len(got), tt.nbytes*2)
			}
			if _, err := hex.DecodeString(got); err != nil {
				t.Fatalf("not hex: %v", err)
			}
			other, err := idgen.RandomHex(tt.nbytes)
			if err != nil {
				t.Fatal(err)
			}
			if got == other {
				t.Fatalf("values collide: %q", got)
			}
		})
	}
}
