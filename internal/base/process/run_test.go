package process_test

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

const venvTool = "endmin-venv-tool"

func installTool(t *testing.T, dir string) string {
	t.Helper()
	name := venvTool
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	must.OK(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, name)
	must.OK(t, os.WriteFile(path, nil, 0o700))
	return path
}

func TestARelativePATHEntryIsSearchedFromTheWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	want := installTool(t, filepath.Join(dir, "bin"))
	got := process.FromEnvPath(dir, []string{venvTool, "-v"}, []string{"PATH=bin"})
	if !slices.Equal(got, []string{want, "-v"}) {
		t.Fatalf("argv = %q, want %q from the bin directory of the working directory", got, want)
	}
}

func TestTheLastPATHEntryOfAnEnvironmentWins(t *testing.T) {
	old, venv := t.TempDir(), t.TempDir()
	installTool(t, old)
	want := installTool(t, venv)
	got := process.FromEnvPath(old, []string{venvTool}, []string{"PATH=" + old, "PATH=" + venv})
	if !slices.Equal(got, []string{want}) {
		t.Fatalf("argv = %q, want %q from the later PATH", got, want)
	}
}

func TestAProgramMissingFromTheEnvironmentPATHKeepsItsName(t *testing.T) {
	got := process.FromEnvPath(t.TempDir(), []string{venvTool}, []string{"PATH=" + t.TempDir()})
	if !slices.Equal(got, []string{venvTool}) {
		t.Fatalf("argv = %q, want the bare name left to the normal lookup", got)
	}
}

func TestAProgramNamedByPathIsNotLookedUp(t *testing.T) {
	dir := t.TempDir()
	installTool(t, filepath.Join(dir, "bin", "sub"))
	named := filepath.Join("sub", venvTool)
	got := process.FromEnvPath(dir, []string{named}, []string{"PATH=bin"})
	if !slices.Equal(got, []string{named}) {
		t.Fatalf("argv = %q, want %q as given", got, named)
	}
}
