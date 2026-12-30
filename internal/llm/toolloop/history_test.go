package toolloop

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/verify"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestWorkerUsesProviderRetentionUnlessOverridden(t *testing.T) {
	for _, mode := range []string{"long", "none", "short"} {
		l := Loop{Model: spec.ModelRef{Provider: "test", ID: "model"}, Client: &llm.Client{Providers: map[string]spec.Provider{"test": {CacheRetention: mode}}}}
		if l.cacheRetention() != mode {
			t.Errorf("retention = %q, want %q", l.cacheRetention(), mode)
		}
		l.CacheRetention = "short"
		if l.cacheRetention() != "short" {
			t.Fatal("ignored explicit override")
		}
	}
}

func TestWorkerProgramsProtectAgentSettings(t *testing.T) {
	l := Loop{Workspace: t.TempDir(), AgentDir: t.TempDir(), Client: &llm.Client{}, Stage: spec.StageImplement}
	_, tools, _, err := l.prepare()
	must.OK(t, err)
	defer l.background.Close()
	args, err := json.Marshal(programArgs{Argv: []string{"strings", filepath.Join(l.AgentDir, "settings.db")}})
	must.OK(t, err)
	if _, err := tools[RunProgramToolName].Run(t.Context(), args); err == nil || !strings.Contains(err.Error(), "settings database") {
		t.Fatalf("guard = %v", err)
	}
}

func TestFailedProgramsAndChecksAreReportedAsFailures(t *testing.T) {
	passed := process.RunResult{Stdout: "exit code: 3 is what it printed"}
	failed := process.RunResult{Stdout: "exit code: 0\n", Code: 2}
	for _, tc := range []struct {
		name, tool, result string
		want               bool
	}{
		{"passing program", RunProgramToolName, verify.CommandReport(passed), false},
		{"failing program", RunProgramToolName, verify.CommandReport(failed), true},
		{"failing program with a note", RunProgramToolName, verify.CommandReport(failed) + "\nruff was missing", true},
		{"passing check", ProjectCheckToolName, verify.CheckReport("go test ./...", passed), false},
		{"failing check", ProjectCheckToolName, verify.CheckReport("go test ./...", failed), true},
		{"file that quotes a failure", ReadFileToolName, verify.CommandReport(failed), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReportsFailure(tc.tool, tc.result); got != tc.want {
				t.Fatalf("ReportsFailure(%s, %q) = %v, want %v", tc.tool, tc.result, got, tc.want)
			}
		})
	}
}
