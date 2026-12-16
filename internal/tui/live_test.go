package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

const streamed = "# Plan\n\nFirst we **read** the code and `then` we write some more of it so that it wraps.\n\n- one item\n- two items\n  - nested **bold** one\n\n1. first\n2. second\n\n```go\nfunc main() {\n\tprintln(1)\n\n\tprintln(2)\n}\n```\n\n| a | b |\n|---|---|\n| 1 | 2 |\n| 3 | 4 |\n\n> a quote that goes\n> on\n\n## Done\n\nA [link](https://example.com/some/long/path) and text.\n\n---\n\nAll good."

// A reply that streams in never loses a row or shows half of a marker, and
// looks the same before and after its last byte.
func TestAStreamingReplyDoesNotJump(t *testing.T) {
	for _, width := range []int{30, 40, 60, 100} {
		tr := newTestTranscript()
		tr.setSize(width)
		rows := 0
		for i := range len(streamed) {
			tr.apply(messageChunk(streamed[i : i+1]))
			tr.revealAll()
			screen := stripped(tr.render())
			if n := strings.Count(screen, "\n"); n < rows {
				t.Fatalf("width %d: %d rows became %d at %q", width, rows, n, streamed[max(i-12, 0):i+1])
			} else {
				rows = n
			}
			if strings.Contains(screen, "**") || strings.Contains(screen, "```") {
				t.Fatalf("width %d: raw markers at %q:\n%s", width, streamed[max(i-12, 0):i+1], screen)
			}
		}
		live := stripped(tr.render())
		tr.finishTurn()
		if final := stripped(tr.render()); final != live {
			t.Fatalf("width %d: the reply changes when it ends\nlive:\n%s\nfinal:\n%s", width, live, final)
		}
	}
}

func TestSettledHoldsHalfAMarker(t *testing.T) {
	for source, want := range map[string]string{
		"text\n``":        "text\n",
		"text\n-":         "text\n",
		"-":               "",
		"1.":              "",
		"a **bo":          "a **bo**",
		"a **":            "a",
		"a **b*":          "a **b**",
		"use `co":         "use `co`",
		"use `":           "use ",
		"`a**b` done":     "`a**b` done",
		"in 2026":         "in 2026",
		"```go\nx := 1\n": "```go\nx := 1\n",
		"a **b** c":       "a **b** c",
	} {
		if got := settled(source); got != want {
			t.Errorf("settled(%q) = %q, want %q", source, got, want)
		}
	}
}

// Whatever is open, drawing again without a change draws the same screen,
// and one that fits the terminal. This is what keeps it from flickering.
func TestTheSameStateDrawsTheSameScreen(t *testing.T) {
	setups := []struct {
		name string
		do   func(*ui)
	}{
		{"widgets", func(a *ui) { a.widgets = map[string][]string{"w": {"one", "two", "three"}} }},
		{"queue", func(a *ui) { a.pending = []pendingInput{{text: strings.Repeat("queued ", 20)}, {text: "b"}} }},
		{"prompt", func(a *ui) { a.ed.setValue(strings.Repeat("long prompt text ", 30)) }},
		{"commands", func(a *ui) { a.ed.setValue("/"); a.refreshCompletion() }},
		{"question", func(a *ui) { a.queueUI(pushQuestion(40)) }},
		{"scrolled", func(a *ui) { a.relayout(); a.scrollBy(-7) }},
	}
	for _, size := range []struct{ w, h int }{{120, 40}, {80, 24}, {54, 30}, {40, 14}, {30, 10}, {80, 8}} {
		for mask := range 1 << len(setups) {
			m, _, _ := newTestApp(t)
			m.ui.now = fixedNow
			m.ui.resize(size.w)
			m.ui.height = size.h
			m.ui.handleEvent(messageChunk(strings.Repeat("some text that wraps\n\n- item\n\n", 3)))
			m.ui.tr.RevealAll()
			var on []string
			for i, setup := range setups {
				if mask&(1<<i) != 0 {
					setup.do(m.ui)
					on = append(on, setup.name)
				}
			}
			m.ui.relayout()
			first := m.ui.view()
			if rows := strings.Count(first, "\n") + 1; rows > size.h {
				t.Fatalf("%v with %v: %d rows", size, on, rows)
			}
			for range 2 { // two, as a state can alternate
				m.ui.relayout()
				if again := m.ui.view(); again != first {
					t.Fatalf("%v with %v is drawn differently:\n%s\n---\n%s", size, on, stripped(first), stripped(again))
				}
			}
		}
	}
}

// The clock and spinner of a working run do not move the layout.
func TestAWorkingRunKeepsItsLayout(t *testing.T) {
	for _, size := range dialogSizes {
		m, _, _ := newTestApp(t)
		m = startTestRun(t, m)
		now := fixedNow()
		m.ui.now = func() time.Time { return now }
		m = step(t, m, tea.WindowSizeMsg{Width: size.w, Height: size.h})
		height := m.ui.viewH
		for range 200 {
			now = now.Add(970 * time.Millisecond)
			m.ui.relayout()
			if m.ui.viewH != height {
				t.Fatalf("%v: the transcript went from %d to %d rows after %s", size, height, m.ui.viewH, fmt.Sprint(now.Sub(fixedNow())))
			}
		}
	}
}
