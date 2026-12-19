//go:build !acpcheck

package borrow

func noop() {}

func Guard(string, []byte) func() {
	return noop
}
