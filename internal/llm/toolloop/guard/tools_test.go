package guard

import (
	"strings"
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

func TestCheckSuggestsWaitUntilForCommandPositionWaits(t *testing.T) {
	for command, want := range map[string]bool{
		"sleep 5 && ls":       true,
		"/bin/sleep 30":       true,
		"sudo sleep 5":        true,
		"watch -n 5 ls":       true,
		"ps aux | grep sleep": false,
		"echo 'watch ls'":     false,
	} {
		notices, block := Check(Strict, command)
		suggested := block && len(notices) > 0 && strings.Contains(notices[0], WaitUntil)
		if suggested != want {
			t.Errorf("Check(Strict, %q) = %q, block %v; suggested %s = %v, want %v", command, notices, block, WaitUntil, suggested, want)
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
