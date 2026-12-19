package testkit

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// WriteAgyStub writes an agy executable that exits cleanly into a new temp dir
// and returns the dir, for tests that only need agy to be resolvable.
func WriteAgyStub(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	name, body := "agy", "#!/bin/sh\nexit 0\n"
	if runtime.GOOS == "windows" {
		name, body = "agy.cmd", "@exit /b 0\r\n"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
		t.Fatalf("write stub agy: %v", err)
	}
	return dir
}

// RunWithoutAgy runs a package's tests with an agy that only fails in front of
// the real one, which would use the developer's account and fill its folders.
func RunWithoutAgy(m *testing.M) int {
	dir, err := os.MkdirTemp("", "endmin-no-agy-")
	if err != nil {
		panic(err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			panic(err)
		}
	}()
	name, body := "agy", "#!/bin/sh\nexit 1\n"
	if runtime.GOOS == "windows" {
		name, body = "agy.cmd", "@exit /b 1\r\n"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
		panic(err)
	}
	if err := os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH")); err != nil {
		panic(err)
	}
	return m.Run()
}
