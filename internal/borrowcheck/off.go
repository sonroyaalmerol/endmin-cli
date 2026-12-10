//go:build !acpcheck

package borrowcheck

func noop() {}

func Guard(string, []byte) func() {
	return noop
}
