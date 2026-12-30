package ops

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func TestTheHandoverNamesTheSystemsAndTheChanges(t *testing.T) {
	done := &journal{targets: func() []string { return []string{"db01", "local"} }}
	must.Equal(t, done.text(), "Systems worked on: db01, local.")
	long := strings.Repeat("step output, ", 400) + "done"
	for i := range 8 {
		done.applied("Applied 1 of 1 steps of \"plan " + string(rune('a'+i)) + "\".\n" + long)
	}
	text := done.text()
	if !strings.Contains(text, `"plan a"`) || !strings.Contains(text, `"plan h"`) || strings.Count(text, "Change:") != 8 || strings.Count(text, long) != 8 {
		t.Fatalf("the handover keeps every change whole:\n%s", text)
	}
}

func TestDeployLikeTasksAreFoundForTheOpsWorkflow(t *testing.T) {
	for task, want := range map[string]bool{
		"Deploy the api to staging and check it rolls out": true,
		"helm upgrade the chart in namespace pr-1":         true,
		"set up a staging environment for the PR":          true,
		"argocd app sync payments":                         true,
		"Read the logs of the api pod in staging":          false,
		"change the row with id 4 in the test database":    false,
		"find out why the deployment's pods crash-loop":    false,
	} {
		if got := wholeOps.MatchString(task); got != want {
			t.Errorf("%q: %v, want %v", task, got, want)
		}
	}
}

func TestChangeHistoryListsTheSessionsReportsNewestFirst(t *testing.T) {
	done := &journal{}
	tool := done.historyTool()
	done.applied("first change")
	done.applied("Cancelled before step 2")
	result, err := tool.Run(t.Context(), nil, nil)
	if err != nil || result.Text != "Cancelled before step 2\n\nfirst change" {
		t.Fatalf("history = %+v, %v", result, err)
	}
}
