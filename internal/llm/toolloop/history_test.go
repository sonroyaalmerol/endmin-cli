package toolloop

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestWorkerShellProtectsAgentSettings(t *testing.T) {
	l := Loop{Workspace: t.TempDir(), AgentDir: t.TempDir(), Client: &llm.Client{}, Stage: spec.StageImplement}
	_, tools, _, err := l.prepare()
	if err != nil {
		t.Fatal(err)
	}
	defer l.background.Close()
	args, err := json.Marshal(bashArgs{Command: "strings " + filepath.Join(l.AgentDir, "settings.db")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tools[BashToolName].Run(t.Context(), args); err == nil || !strings.Contains(err.Error(), "settings database") {
		t.Fatalf("guard = %v", err)
	}
}
