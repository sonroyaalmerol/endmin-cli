package dialog

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func assertFits(t *testing.T, name, out string, width int) {
	t.Helper()
	for i, line := range strings.Split(out, "\n") {
		if got := ansi.StringWidth(line); got > width {
			t.Fatalf("%s line %d is %d columns, want <= %d: %q", name, i+1, got, width, line)
		}
	}
}
