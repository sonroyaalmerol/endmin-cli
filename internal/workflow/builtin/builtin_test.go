package builtin

import (
	"io/fs"
	"slices"
	"testing"
)

func TestEveryBuiltInWorkflowIsNamed(t *testing.T) {
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, entry := range entries {
		dirs = append(dirs, entry.Name())
	}
	names := slices.Sorted(slices.Values(Names()))
	if !slices.Equal(dirs, names) {
		t.Fatalf("names = %v, want those of the directories, %v", names, dirs)
	}
}
