package changeplan

import (
	"context"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/backups"
)

type rollbackApprover struct{ asked []string }

func (a *rollbackApprover) HasUI() bool { return true }

func (a *rollbackApprover) Select(_ context.Context, title string, _ []string) (string, bool) {
	a.asked = append(a.asked, title)
	return optionRollback, true
}

func TestRollbackWithoutAKeeperOffersNoBackupOnlyUndo(t *testing.T) {
	ui := &rollbackApprover{}
	a := &applier{deps: Deps{Approver: ui}}
	plan := Plan{Steps: []Step{{Why: "touch", Run: "true", Check: "true"}}}
	done := []outcome{{step: 0, ran: true, phase: "run", err: context.Canceled, kept: backups.Kept{Absent: []string{"/tmp/new"}}}}
	got := a.offerRollback(t.Context(), plan, []remote.Target{{}}, done, func(string) {})
	if len(ui.asked) != 0 || !strings.Contains(got, "No step that ran has a rollback or a backup") {
		t.Fatalf("asked %v, message %q", ui.asked, got)
	}
}
