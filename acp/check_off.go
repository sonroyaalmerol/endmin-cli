//go:build !acpcheck

package acp

func noopGuard() {}

func guardBorrowed(string, []byte) func() {
	return noopGuard
}

func GuardBorrowed(string, []byte) func() {
	return noopGuard
}
