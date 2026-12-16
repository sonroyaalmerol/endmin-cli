package glossary

import "testing"

func TestGrammarTellsAVerbFromAThing(t *testing.T) {
	for _, c := range []struct {
		term, kind, name, source string
		want                     bool
	}{
		{"run", "func", "RunCommand", "func RunCommand(ctx context.Context, argv []string) Result {", false},
		{"run", "func", "runGit", "func runGit(dir string) error {", false},
		{"run", "func", "RunStatus", "func RunStatus(run Run) string {", true},
		{"run", "method", "StartRun", "func (c *Core) StartRun(ctx context.Context, t Task) error {", true},
		{"run", "func", "TestAnApprovedPlanRunsEveryStep", "func TestAnApprovedPlanRunsEveryStep(t *testing.T) {", false},
		{"run", "func", "TestTheUserApprovesBeforeItRuns", "func TestTheUserApprovesBeforeItRuns(t *testing.T) {", false},
		{"run", "func", "TestAClosedRunIsGone", "func TestAClosedRunIsGone(t *testing.T) {", true},
		{"run", "func", "TestCleanupRemovesRuns", "func TestCleanupRemovesRuns(t *testing.T) {", true},
		{"run", "field", "RunID", "RunID string", true},
		{"run", "type", "Run", "type Run struct {", true},
		{"job", "func", "JobPath", "func JobPath(id string) string {", true},
	} {
		if got := Likely(c.term, Name{Kind: c.kind, Name: c.name, Source: c.source}); got != c.want {
			t.Errorf("%s %s: %v", c.kind, c.name, got)
		}
	}
	for line, want := range map[string]bool{
		"// Run is one run of the program.":           true,
		"// the last finished run is kept":            true,
		"// RunNow runs it at once.":                  false,
		"// what the user wants to run":               false,
		"// a tool that can run twice":                false,
		"// Close ends the run.":                      true,
		"// ids look like run-a1B2c3":                 true,
		"// the run's folder":                         true,
		"Run `make` before this. Run the tests again": false,
	} {
		if got := LikelyText("run", line); got != want {
			t.Errorf("%q: %v", line, got)
		}
	}
	if !LikelyText("job", "// jobs wait here") {
		t.Error("job is no verb")
	}
}
