//go:build acpcheck

package borrowcheck

import (
	"fmt"
	"hash/maphash"
)

var seed = maphash.MakeSeed()

func Guard(what string, data []byte) func() {
	sum := maphash.Bytes(seed, data)
	return func() {
		if maphash.Bytes(seed, data) != sum {
			panic(fmt.Sprintf("acp: %s mutated borrowed buffer", what))
		}
	}
}
