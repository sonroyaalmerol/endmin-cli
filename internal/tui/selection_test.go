package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// reversed is the text a line shows highlighted, as a terminal would.
func reversed(line string) string {
	var out strings.Builder
	on := false
	for line != "" {
		if rest, ok := strings.CutPrefix(line, "\x1b["); ok {
			params, after, _ := strings.Cut(rest, "m")
			for _, p := range strings.Split(params, ";") {
				switch p {
				case "", "0", "27":
					on = false
				case "7":
					on = true
				}
			}
			line = after
			continue
		}
		next := strings.IndexByte(line[1:], '\x1b') + 1
		if next == 0 {
			next = len(line)
		}
		if on {
			out.WriteString(line[:next])
		}
		line = line[next:]
	}
	return out.String()
}

func highlighted(a *ui) string {
	var lines []string
	for _, line := range strings.Split(a.view(), "\n")[:a.viewH] {
		if text := reversed(line); text != "" {
			lines = append(lines, strings.TrimRight(text, " "))
		}
	}
	return strings.Join(lines, "\n")
}

func drag(a *ui, x1, y1, x2, y2 int) {
	a.mousePress(tea.Mouse{Button: tea.MouseLeft, X: x1, Y: y1})
	a.mouseMotion(tea.Mouse{Button: tea.MouseLeft, X: x2, Y: y2})
}

// What is highlighted is what is under the mouse and what gets copied: over
// styles that change, wide characters, short lines, and text that streams.
func TestTheHighlightIsWhatIsCopied(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	m = step(t, m, tea.WindowSizeMsg{Width: 60, Height: 30})
	a := m.ui
	a.handleEvent(messageChunk("Use **bold words** and `code` here 日本語 🚀 end.\n\nshort\n\nlast line of it"))
	a.tr.RevealAll()
	a.relayout()
	rows := strings.Split(stripped(a.view()), "\n")
	find := func(text string) (int, int) {
		t.Helper()
		for y, row := range rows {
			if before, _, ok := strings.Cut(row, text); ok {
				return ansi.StringWidth(before), y
			}
		}
		t.Fatalf("%q is not on screen:\n%s", text, strings.Join(rows, "\n"))
		return 0, 0
	}
	x, y := find("bold")
	endX, _ := find("here")
	drag(a, x, y, endX+3, y)
	if got := highlighted(a); got != "bold words and code here" {
		t.Fatalf("highlight over changing styles = %q", got)
	}
	if got := a.sel.text(); got != "bold words and code here" {
		t.Fatalf("copy = %q", got)
	}
	if stripped(a.view()) != strings.Join(rows, "\n") {
		t.Fatal("selecting changed the text on screen")
	}
	a.clearSelection()

	x, y = find("日本語")
	endX, _ = find("🚀")
	drag(a, x, y, endX+5, y)
	if got := highlighted(a); got != "日本語 🚀 end" || a.sel.text() != got {
		t.Fatalf("wide characters: highlight %q, copy %q", got, a.sel.text())
	}
	a.clearSelection()

	// From past the end of a short line to the next ones, and backwards.
	_, y = find("short")
	_, lastY := find("last line")
	drag(a, 50, y, 8, lastY)
	if got := a.sel.text(); strings.Contains(got, "t\n") || strings.Contains(highlighted(a), "t\n") || !strings.HasPrefix(strings.TrimSpace(got), "last") {
		t.Fatalf("from past a line's end: highlight %q, copy %q", highlighted(a), got)
	}
	a.clearSelection()
	x, y = find("last")
	drag(a, x+8, y, x, y)
	if got := a.sel.text(); got != "last line" || highlighted(a) != got {
		t.Fatalf("backwards: highlight %q, copy %q", highlighted(a), got)
	}

	// The reply goes on: neither the highlight nor the copy moves.
	before := highlighted(a)
	for range 40 {
		m = step(t, m, eventMsg{ev: messageChunk("\n\nmore text comes in\n\n- and more")})
		a.tr.RevealAll()
		a.relayout()
	}
	if got := highlighted(a); got != before {
		t.Fatalf("the highlight moved while text streamed in: %q, was %q", got, before)
	}
	if a.sel.text() != "last line" {
		t.Fatalf("the copy changed while text streamed in: %q", a.sel.text())
	}
	a.mouseRelease(tea.Mouse{Button: tea.MouseLeft})
	if a.sel.active() || !strings.Contains(stripped(a.view()), "more text comes in") {
		t.Fatal("the transcript did not go on after the selection")
	}
}

// Copying gives the words back as they were written: no margin or markers,
// wrapped lines whole, and code and lists line by line.
func TestCopiedTextReadsAsWritten(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	m = step(t, m, tea.WindowSizeMsg{Width: 44, Height: 60})
	a := m.ui
	code := "func main() {\n    fmt.Println(\"a fairly long line\")\n    x := 1\n\n\n    return\n}"
	a.handleEvent(messageChunk("The **first paragraph** is long enough that it has to wrap over `several` rows of the screen.\n\n```go\n" + code + "\n```\n\n- one item that also wraps because it is long\n- two\n\nSee https://example.com/a/very/long/address/that/is/cut/somewhere for more."))
	a.tr.RevealAll()
	a.relayout()
	rows := strings.Split(stripped(a.view()), "\n")
	top, bottom := -1, 0
	for y, row := range rows {
		if strings.Contains(row, "●") {
			top = y
		}
		if strings.Contains(row, "for more.") {
			bottom = y
		}
	}
	want := "The first paragraph is long enough that it has to wrap over several rows of the screen.\n\n" + code +
		"\n\n• one item that also wraps because it is long\n• two\n\nSee https://example.com/a/very/long/address/that/is/cut/somewhere for more."
	drag(a, 0, top, 43, bottom)
	if got := a.sel.text(); got != want {
		t.Fatalf("copied:\n%s\n\nwant:\n%s\n\nscreen:\n%s", got, want, strings.Join(rows, "\n"))
	}
	a.clearSelection()
	// From the middle of a line, the first one has no margin to lose.
	drag(a, 7, top, 43, top+1)
	if got := a.sel.text(); !strings.HasPrefix(got, "first paragraph is long") || strings.Contains(got, "\n") {
		t.Fatalf("from the middle of a line: %q", got)
	}
}
