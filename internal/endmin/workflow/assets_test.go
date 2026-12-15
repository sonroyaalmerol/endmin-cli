package workflow

import (
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
)

var embedded = []string{
	"prompts/endmin.md",
	"workflows/endmin/CONTEXT.md",
	"workflows/endmin/stages/01_research/CONTEXT.md",
	"workflows/endmin/stages/02_design/CONTEXT.md",
	"workflows/endmin/stages/03_plan/CONTEXT.md",
	"workflows/endmin/stages/04_execute/CONTEXT.md",
	"workflows/endmin/workers/discover.md",
	"workflows/endmin/workers/review.md",
}

func TestFilesEmbedsTheContractsAndTheSystemPrompt(t *testing.T) {
	var got []string
	err := fs.WalkDir(AssetFS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		got = append(got, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, embedded) {
		t.Fatalf("embedded files = %s, want %s", strings.Join(got, " "), strings.Join(embedded, " "))
	}
	for _, path := range embedded {
		info, err := fs.Stat(AssetFiles(), path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			t.Errorf("fs.Stat(Files(), %q) = %+v, %v, want a non-empty regular file", path, info, err)
		}
	}
	for _, path := range []string{"adapters", "workflows/endmin/runs", "adapters/pi"} {
		if _, err := fs.Stat(AssetFS, path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("fs.Stat(FS, %q) = %v, want %v", path, err, fs.ErrNotExist)
		}
	}
}
