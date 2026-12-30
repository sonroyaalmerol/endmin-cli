package toolloop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestGitInspectNamesTheFilesItsCallerMayNotRead(t *testing.T) {
	dir := testkit.GitRepo(t)
	for name, body := range map[string]string{"main.go": "package main\n", "a.bat": "echo\n", ".env": "KEY=1\n"} {
		must.OK(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600))
	}
	testkit.GitCommitAll(t, dir, "files")
	tool := GitInspectTool(dir, nil, func(path string) bool { return strings.HasSuffix(path, ".go") }, func(path string) bool { return path != ".env" })
	out, err := tool.Run(t.Context(), json.RawMessage(`{"action":"tree"}`))
	must.OK(t, err)
	if !strings.Contains(out, "main.go\n") || !strings.Contains(out, `"a.bat"`) || strings.Contains(out, ".env") {
		t.Fatalf("tree = %q, want a.bat named as unread and .env left out", out)
	}
}
