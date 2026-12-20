package dialog

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	stylepkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/style"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func TestSelectorHeadsEachGroupUntilSearched(t *testing.T) {
	st := stylepkg.NewStyles()
	sel := NewSelector(&st, "s", "Settings", []view.Option{
		{ID: "a", Label: "alpha", Group: "Models"},
		{ID: "b", Label: "beta"},
		{ID: "c", Label: "gamma", Group: "Storage"},
	}, true)
	got := ansi.Strip(sel.Render(60))
	if !strings.Contains(got, "Models") || !strings.Contains(got, "Storage") || strings.Index(got, "Storage") > strings.Index(got, "gamma") {
		t.Fatalf("render = %q, want a heading above each group", got)
	}
	sel.SetQuery("gam")
	sel.Refilter()
	if got := ansi.Strip(sel.Render(60)); strings.Contains(got, "Storage") {
		t.Fatalf("render = %q, want no headings while searching", got)
	}
}
