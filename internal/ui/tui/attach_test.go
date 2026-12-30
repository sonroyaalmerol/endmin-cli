package tui

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func putFile(t *testing.T, path, text string) string {
	t.Helper()
	must.OK(t, os.MkdirAll(filepath.Dir(path), 0o700))
	must.OK(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

func TestOnlyAListOfFullPathsIsADrop(t *testing.T) {
	dir := t.TempDir()
	spaced := putFile(t, filepath.Join(dir, "my notes.txt"), "x")
	plain := putFile(t, filepath.Join(dir, "b.pdf"), "x")
	link := func(path string) string {
		path = strings.ReplaceAll(filepath.ToSlash(path), " ", "%20")
		return "file://" + strings.Repeat("/", 1-strings.Count(path[:1], "/")) + path
	}
	pastes := []string{`"` + spaced + `" ` + plain, link(spaced) + "\n" + link(plain)}
	if runtime.GOOS != "windows" { // where a backslash separates, not escapes
		pastes = append(pastes, "'"+spaced+"' "+plain, strings.ReplaceAll(spaced, " ", `\ `)+"\n"+plain)
	}
	for _, paste := range pastes {
		if got := pastedPaths(paste); len(got) != 2 || got[0] != spaced || got[1] != plain {
			t.Errorf("pastedPaths(%q) = %q", paste, got)
		}
	}
	if got := pastedPaths(spaced + "\n"); len(got) != 1 || got[0] != spaced {
		t.Errorf("a path with a bare space = %q", got)
	}
	t.Chdir(dir)
	for _, paste := range []string{"fix " + plain, plain + " is broken", "b.pdf", "/", "", "/login", dir + "/missing", "a\nb"} {
		if got := pastedPaths(paste); got != nil {
			t.Errorf("%q was taken for files: %q", paste, got)
		}
	}
}
