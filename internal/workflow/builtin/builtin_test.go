package builtin

import (
	"io/fs"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func TestEveryBuiltInWorkflowIsNamed(t *testing.T) {
	entries, err := fs.ReadDir(files, ".")
	must.OK(t, err)
	var dirs []string
	for _, entry := range entries {
		dirs = append(dirs, entry.Name())
	}
	names := slices.Sorted(slices.Values(Names()))
	if !slices.Equal(dirs, names) {
		t.Fatalf("names = %v, want those of the directories, %v", names, dirs)
	}
}
