package dialog

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

func spacingDialogs() map[string]Dialog {
	label := strings.Repeat("a-long-selector-label-that-needs-truncation ", 3)
	doc := strings.Repeat("the dialog documentation wraps inside the chrome ", 4)
	sel := NewSelector(testStyles(), "test", "A very long selector title that must fit", []Item{
		{ID: "one", Label: label, Detail: strings.Repeat("detail ", 8), Tag: "[tag]", Current: true, Doc: doc},
		{ID: "two", Label: "short", Detail: "fast"},
	}, true)
	sel.SetSubtitle(label)
	sel.SetStatus(label)
	ask := NewAsk(testStyles(), "ask", "A very long question that must fit the dialog width", false)
	ask.Doc = doc
	ask.Hint = "enter save · esc cancel · empty resets"
	ask.SetErr(label)
	prompt := NewPrompt(testStyles(), "prompt", strings.Repeat("A long prompt title that wraps across rows ", 4))
	return map[string]Dialog{"selector": sel, "ask": ask, "prompt": prompt}
}

func TestDialogsFitTheWidth(t *testing.T) {
	for _, width := range []int{20, 40, 60, 120} {
		for name, d := range spacingDialogs() {
			assertFits(t, name, d.Render(width), width)
		}
	}
}

func TestDialogTitlesStartAtTheGutter(t *testing.T) {
	for _, width := range []int{20, 40, 60, 120} {
		for name, d := range spacingDialogs() {
			out := stripped(d.Render(width))
			first := strings.Split(out, "\n")[0]
			if !strings.HasPrefix(first, strings.Repeat(" ", styles.Gutter)) {
				t.Fatalf("%s at %d title = %q", name, width, first)
			}
			if strings.HasPrefix(first, strings.Repeat(" ", styles.Gutter+1)) {
				t.Fatalf("%s at %d title = %q", name, width, first)
			}
		}
	}
}

type longDialog struct {
	id   string
	text string
}

func (d *longDialog) ID() string {
	return d.id
}

func (d *longDialog) HandleMsg(tea.Msg) Action {
	return ActionNone{}
}

func (d *longDialog) Render(int) string {
	return d.text
}

func TestOverlayClipsToTheWidth(t *testing.T) {
	var o Overlay
	o.Push(&longDialog{id: "long", text: strings.Repeat("x", 200)})
	assertFits(t, "overlay", o.Render(20), 20)
}
