package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestTranscriptUserMessageFillsWidth(t *testing.T) {
	tr := newTestTranscript()
	tr.setSize(40)
	tr.pushUser("i need you to check for bugs")
	for i, line := range strings.Split(tr.render(), "\n") {
		if got := ansi.StringWidth(line); got != 40 {
			t.Fatalf("line %d width = %d, want 40: %q", i, got, line)
		}
	}
}
