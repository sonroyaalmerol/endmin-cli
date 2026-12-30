package coding_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

func writeSources(t *testing.T, e *env, count int) {
	t.Helper()
	for i := range count {
		must.OK(t, os.WriteFile(filepath.Join(e.project, fmt.Sprintf("part%d.go", i)), []byte("package retry\n"), 0o600))
	}
}

func TestAFastExecuteThatChangesManyFilesIsWarned(t *testing.T) {
	e := newEnv(t)
	startFastExecuteWith(t, e, func() { useFastGit(e, &fastGitState{}) })
	if block := fastToolCall(e); block != nil {
		t.Fatalf("call before any change = %+v, want allowed", block)
	}
	writeSources(t, e, 6)
	expectBlock(t, fastToolCall(e), fmt.Sprintf(workflow.ErrFastYellowFmt, "changed files: 6, at the yellow limit of 6"))
}

func TestFilesChangedWhileTheAgentWasIdleDoNotCountAsItsScope(t *testing.T) {
	e := newEnv(t)
	startFastExecuteWith(t, e, func() { useFastGit(e, &fastGitState{}) })
	writeSources(t, e, 6)
	if block := fastToolCall(e); block != nil {
		t.Fatalf("call after an operator's edits = %+v, want allowed", block)
	}
}

func TestRepeatedReviewFindingsStopAFastExecute(t *testing.T) {
	e := newEnv(t)
	id := startFastExecute(t, e)
	_, err := e.store.UpdateState(id, func(st *workflow.State) {
		st.Trails = map[string]progress.Trail{"findings": {"a", "b", "c"}}
	})
	must.OK(t, err)
	reason := "reviews with findings: 3, at the red limit of 3"
	expectBlock(t, fastToolCall(e), fastStoppedReason(e, id, reason, workflow.StagePlan))
}

func TestANewCheckFailureWarnsAFastExecute(t *testing.T) {
	e := newEnv(t)
	id := startFastExecute(t, e)
	record := `{"id":"ev-1","kind":"check","delta":{"new":[{"name":"TestRetry"}]}}`
	must.OK(t, e.store.WriteFile(filepath.Join(e.store.RunDir(id), "evidence", "001-check.json"), []byte(record), 0o600))
	expectBlock(t, fastToolCall(e), fmt.Sprintf(workflow.ErrFastYellowFmt, "new check failures: 1, at the yellow limit of 1"))
}

func TestARecoveryNoteRecordsTheModifiedFilesAndTheWorkingContext(t *testing.T) {
	e := newEnv(t)
	id := startFastExecuteWith(t, e, func() { useFastGit(e, &fastGitState{}) })
	fastToolCall(e)
	writeSources(t, e, 1)
	fastToolCall(e)
	e.handoff("# Blocked evidence", "blocked")
	e.nextAuto()
	note := e.readFile(filepath.Join(e.store.RunDir(id), "recovery-1.md"))
	for _, want := range []string{"Passes: 0 implementation, 0 refine, 0 failed.", "### Files the run modified\npart0.go\n", "<working-context run=\"" + id + "\""} {
		if !strings.Contains(note, want) {
			t.Errorf("recovery-1.md lacks %q, which the next pass needs:\n%s", want, note)
		}
	}
}
