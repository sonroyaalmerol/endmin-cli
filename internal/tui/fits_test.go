package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

func testLayout(width, height int) common.Layout {
	return common.NewLayout(width, height)
}

func completerView(c *completer, width int) string {
	return c.view(testLayout(width, 40), newStyles(), styles.CompleterMaxRows)
}

func assertFits(t *testing.T, name, out string, width int) {
	t.Helper()
	for i, line := range strings.Split(out, "\n") {
		if got := ansi.StringWidth(line); got > width {
			t.Fatalf("%s line %d is %d columns, want <= %d: %q", name, i+1, got, width, line)
		}
	}
}
