package guard

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
)

func TestRedirectsToNullSinksAreNotFileWrites(t *testing.T) {
	for _, sink := range []string{"/dev/null", "NUL", "$null"} {
		call := shell.Call{Redirects: []shell.Redirect{{Word: shell.Word{Text: sink}, Write: true}}}
		if writesFile(call) {
			t.Errorf("redirect to %q was counted as a file write", sink)
		}
	}
	for _, target := range []string{"out.txt", "NUL.txt"} {
		call := shell.Call{Redirects: []shell.Redirect{{Word: shell.Word{Text: target}, Write: true}}}
		if !writesFile(call) {
			t.Errorf("redirect to %q was not counted as a file write", target)
		}
	}
}

func TestReferencesOutsideWorkspaceDetectsWindowsPaths(t *testing.T) {
	for _, text := range []string{`..\secret`, `"..\secret"`, `foo\..\secret`, `%USERPROFILE%\file`, `%LOCALAPPDATA%\cache`, `$env:APPDATA\cfg`} {
		call := shell.Call{Args: []shell.Word{{Text: text}}}
		if !referencesOutsideWorkspace(call) {
			t.Errorf("%q was not seen as outside the workspace", text)
		}
	}
	for _, text := range []string{"main.go", `internal\llm\toolloop\guard\tools.go`, `print("loading...\n")`, `python3 -c 'print("loading...\n")'`} {
		call := shell.Call{Args: []shell.Word{{Text: text}}}
		if referencesOutsideWorkspace(call) {
			t.Errorf("%q was seen as outside the workspace", text)
		}
	}
}
