package toolloop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestRunProgramRefusesADiscardEvenWithTheShellGuardOff(t *testing.T) {
	testkit.RequireGit(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	path := filepath.Join(dir, "README.md")
	must.OK(t, os.WriteFile(path, []byte("committed\n"), 0o600))
	testkit.Git(t, dir, "add", "-A")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
	must.OK(t, os.WriteFile(path, []byte("user edit\n"), 0o600))
	tool := runProgramTool(workspace{root: dir, guard: guard.Off})
	out, err := tool.Run(t.Context(), json.RawMessage(`{"argv":["git","restore","README.md"]}`))
	if err == nil {
		t.Fatalf("git restore ran (%q); want it refused before it starts", out)
	}
	if !strings.Contains(err.Error(), "edit_file") {
		t.Fatalf("refusal = %q, want it to point at edit_file for undoing the worker's own edits", err)
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil || string(data) != "user edit\n" {
		t.Fatalf("README.md after the refused restore = %q, %v; want the uncommitted edit kept", data, readErr)
	}
}
