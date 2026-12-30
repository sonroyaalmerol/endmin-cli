package coding_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func TestWorkflowDeltaShowsWhatTheLastCheckDidNotSee(t *testing.T) {
	testkit.RequireGit(t)
	e := newEnv(t)
	initGoProject(t, e.project)
	e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	write := func(name, text string) {
		t.Helper()
		must.OK(t, os.WriteFile(filepath.Join(e.project, name), []byte(text), 0o600))
	}
	delta := func(args string, want ...string) string {
		t.Helper()
		res, err := e.execute(coding.ToolWorkflowDelta, args)
		must.OK(t, err)
		for _, text := range want {
			if !strings.Contains(res.Text, text) {
				t.Errorf("delta %s lacks %q:\n%s", args, text, res.Text)
			}
		}
		return res.Text
	}
	write("seen.go", "package retry\n\nconst Seen = 1\n")
	delta(`{}`, "1 files changed since the last check", "seen.go +3 -0", "no recorded check covers these", "no check recorded yet")
	res, err := e.execute("workflow_check", `{}`)
	must.OK(t, err)
	if res.IsError {
		t.Fatal(res.Text)
	}
	delta(`{}`, "Nothing changed since the last check.", "CURRENT workspace")

	write("seen.go", "package retry\n\nconst Seen = 2\n")
	write("later.go", "package retry\n\nfunc Later() {}\n")
	got := delta(`{"diff":true}`, "2 files changed", "seen.go +1 -1", "later.go +3 -0", "STALE workspace", "-const Seen = 1", "+const Seen = 2", "Later")
	if strings.Contains(got, "covers these, so they are compared with the last commit: later.go, seen.go") {
		t.Errorf("the checked file was compared with the commit:\n%s", got)
	}
	delta(`{"since":"commit"}`, "2 files changed since the last commit", "seen.go +3 -0")
	delta(`{"since":"review"}`, "no recorded review covers these")
	if _, err := e.execute(coding.ToolWorkflowDelta, `{"since":"yesterday"}`); err == nil {
		t.Error("an unknown starting point was accepted")
	}
	must.OK(t, os.Remove(filepath.Join(e.project, "later.go")))
	write("seen.go", "package retry\n\nconst Seen = 1\n")
	delta(`{}`, "Nothing changed since the last check.")
}
