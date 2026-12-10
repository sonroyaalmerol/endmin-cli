//go:build acpcheck

package acp

import (
	"fmt"
	"hash/maphash"
)

var guardSeed = maphash.MakeSeed()

func guardBorrowed(what string, data []byte) func() {
	sum := maphash.Bytes(guardSeed, data)
	return func() {
		if maphash.Bytes(guardSeed, data) != sum {
			panic(fmt.Sprintf("acp: %s mutated borrowed buffer", what))
		}
	}
}

func GuardBorrowed(what string, data []byte) func() {
	return guardBorrowed(what, data)
}
