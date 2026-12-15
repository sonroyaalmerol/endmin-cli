//go:build !acpcheck

package base

func noop() {}

func BorrowGuard(string, []byte) func() {
	return noop
}
