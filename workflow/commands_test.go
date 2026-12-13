package workflow

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
)

func TestCommands(t *testing.T) {
	got := Commands()
	if len(got) == 0 {
		t.Fatal("Commands() returned no commands")
	}
	if !slices.IsSorted(got) {
		t.Fatalf("Commands() is not sorted: %v", got)
	}
	if !slices.Contains(got, endmin.CmdWorkflow) {
		t.Fatalf("Commands() does not contain %q: %v", endmin.CmdWorkflow, got)
	}
	for _, name := range got {
		if !commandNames[name] {
			t.Fatalf("Commands() returned an unknown command %q", name)
		}
	}
	if len(got) != len(commandNames) {
		t.Fatalf("Commands() returned %d names, want %d", len(got), len(commandNames))
	}
}
