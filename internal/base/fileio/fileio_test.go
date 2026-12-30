package fileio_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

func TestWriteMissingDir(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "missing", "file.txt")
	if err := fileio.WriteAtomic(target, []byte("data"), 0o600); err == nil {
		t.Fatal("expected error")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		must.Equal(t, e.Name(), "missing")
	}
}

func TestIsBinaryFindsANULInTheFirstEightKiB(t *testing.T) {
	data := bytes.Repeat([]byte("a"), 16<<10)
	data[8191] = 0
	if !fileio.IsBinary(data) {
		t.Fatal("IsBinary = false, want true for a NUL in the first 8 KiB")
	}
}

func TestIsBinaryIgnoresANULPastTheFirstEightKiB(t *testing.T) {
	data := bytes.Repeat([]byte("a"), 16<<10)
	data[8192] = 0
	if fileio.IsBinary(data) {
		t.Fatal("IsBinary = true, want false for a NUL past the first 8 KiB")
	}
}
