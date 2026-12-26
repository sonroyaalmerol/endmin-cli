//go:build unix

package core

import (
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func kernelRelease(t *testing.T) string {
	t.Helper()
	var name unix.Utsname
	if err := unix.Uname(&name); err != nil {
		t.Fatalf("cannot read the kernel release: %v", err)
	}
	release := strings.TrimSpace(unix.ByteSliceToString(name.Release[:]))
	if release == "" {
		t.Fatal("kernel release is empty, want the release that uname -r prints")
	}
	return release
}
