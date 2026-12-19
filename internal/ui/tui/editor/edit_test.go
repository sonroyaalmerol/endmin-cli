package editor

import (
	"slices"
	"testing"
)

func TestCommand(t *testing.T) {
	t.Setenv("VISUAL", `"Program Files/Code" -w "two words"`)
	t.Setenv("EDITOR", "vim")
	if got := Command(); !slices.Equal(got, []string{"Program Files/Code", "-w", "two words"}) {
		t.Fatalf("VISUAL gave %q", got)
	}
	t.Setenv("VISUAL", "")
	if got := Command(); !slices.Equal(got, []string{"vim"}) {
		t.Fatalf("EDITOR gave %q", got)
	}
	t.Setenv("EDITOR", "")
	if got := Command(); !slices.Equal(got, []string{defaultEditorCommand}) {
		t.Fatalf("default gave %q", got)
	}
}
