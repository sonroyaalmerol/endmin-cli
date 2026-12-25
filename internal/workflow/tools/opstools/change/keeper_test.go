package change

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
	a := New(Deps{Approver: ui})
	done := outcome{ran: true, phase: "run", err: context.Canceled, kept: backups.Kept{Absent: []string{"/tmp/new"}}}
	got := a.offerRollback(t.Context(), Change{Why: "touch", Command: "true", Check: "true"}, remote.Target{}, &done, func(string) {})
	if len(ui.asked) != 0 || !strings.Contains(got, "There is no rollback or backup") {
		t.Fatalf("asked %v, message %q", ui.asked, got)
	}
}
