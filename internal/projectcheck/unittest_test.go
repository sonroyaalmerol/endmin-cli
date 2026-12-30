package projectcheck

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/programs"
)

func TestUnittestRunsWhatPytestCannot(t *testing.T) {
	bin := t.TempDir()
	must.OK(t, os.WriteFile(filepath.Join(bin, "python3"), []byte("#!/bin/sh\n"), 0o700))
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	if programs.Locate("pytest") || !programs.Locate("python3") {
		t.Skip("this machine finds its programs elsewhere")
	}
	const unit = "import unittest\n"
	for name, tt := range map[string]struct {
		files map[string]string
		want  string
	}{
		"unittest files":          {map[string]string{"test_a.py": unit}, "python3"},
		"a file that uses pytest": {map[string]string{"test_a.py": unit, "test_b.py": unit + "import pytest\n"}, "pytest"},
		"plain functions":         {map[string]string{"test_a.py": "def test_a(): pass\n"}, "pytest"},
		"configured pytest":       {map[string]string{"test_a.py": unit, "pytest.ini": ""}, "pytest"},
		"tests out of reach":      {map[string]string{"test_a.py": unit, "tests/test_b.py": unit}, "pytest"},
		"a name it does not find": {map[string]string{"test_a.py": unit, "b_test.py": unit}, "pytest"},
	} {
		argv, err := Request{Kind: KindTest}.Argv(projectTree(t, tt.files))
		if err != nil || argv[0] != tt.want {
			t.Errorf("%s: argv = %q, %v, want %s", name, argv, err, tt.want)
		}
	}
	root := projectTree(t, map[string]string{"api/test_a.py": unit, "web/a.test.js": ""})
	got, err := Projects(root)
	if want := []string{"api:python3-test", "web:node-test"}; err != nil || !slices.Equal(labels(got), want) {
		t.Errorf("Projects = %q, %v, want %q", labels(got), err, want)
	}
}
