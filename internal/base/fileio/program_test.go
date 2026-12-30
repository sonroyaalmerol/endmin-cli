package fileio_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

func TestIsProgram(t *testing.T) {
	dir := t.TempDir()
	for name, want := range map[string]struct {
		text    string
		program bool
	}{
		"elf": {"\x7fELF\x02\x01", true}, "macho": {"\xcf\xfa\xed\xfe\x07", true}, "pe": {"MZ\x90\x00", true},
		"script": {"#!/bin/sh\n", false}, "empty": {"", false}, "short": {"M", false},
	} {
		path := filepath.Join(dir, name)
		must.OK(t, os.WriteFile(path, []byte(want.text), 0o700))
		if got := fileio.IsProgram(path); got != want.program {
			t.Errorf("IsProgram(%s) = %v", name, got)
		}
	}
	if fileio.IsProgram(dir) || fileio.IsProgram(filepath.Join(dir, "missing")) {
		t.Error("a directory or a missing file is a program")
	}
}
