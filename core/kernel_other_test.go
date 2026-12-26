//go:build !unix

package core

import "testing"

func kernelRelease(t *testing.T) string {
	t.Helper()
	t.Skip("Linux technician uname -r test requires unix")
	return ""
}
