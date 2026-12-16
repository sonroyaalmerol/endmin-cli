package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/acp"
)

// pushQuestion is a GitOps push question with a diff of n lines.
func pushQuestion(n int) uiRequestData {
	var diff strings.Builder
	for i := range n {
		fmt.Fprintf(&diff, "+\tline %d of the diff, which is %s\n", i+1, strings.Repeat("long ", i%30))
	}
	return uiRequestData{RequestID: "push", Kind: "select", Options: []string{"Commit and push", "Don't push"},
		Title: "Commit and push this change to main on https://codeberg.org/me/k8s-apps.git?\n\nfix(vpn): clean up rules\n\n" + diff.String()}
}

var dialogSizes = []struct{ w, h int }{
	{200, 60}, {120, 40}, {80, 24}, {60, 20}, {54, 40}, {40, 15}, {30, 12}, {20, 10}, {100, 9}, {80, 8},
}

func TestEveryDialogFitsEveryTerminal(t *testing.T) {
	long := strings.Repeat("a long answer that has to wrap to be read ", 6)
	many := make([]string, 30)
	for i := range many {
		many[i] = fmt.Sprintf("option %d %s", i+1, long[:i*7%len(long)])
	}
	dialogs := map[string]struct {
		open func(*ui)
		// sees are texts that must be on screen at any size: the answers.
		sees []string
	}{
		"push": {func(a *ui) { a.queueUI(pushQuestion(400)) }, []string{"1. Commit", "2. Don't"}},
		"short": {func(a *ui) {
			a.queueUI(uiRequestData{RequestID: "q", Kind: "select", Title: "Go on?", Options: []string{"Yes", "No"}})
		}, []string{"1. Yes", "2. No"}},
		"many options": {func(a *ui) {
			a.queueUI(uiRequestData{RequestID: "q", Kind: "select", Title: long + long, Options: many})
		}, []string{"→ 1. option"}},
		"long options": {func(a *ui) {
			a.queueUI(uiRequestData{RequestID: "q", Kind: "select", Title: "Which?", Options: []string{long, long}, Other: true})
		}, []string{"→ 1. a long"}},
		"editor": {func(a *ui) {
			a.queueUI(uiRequestData{RequestID: "q", Kind: "editor", Title: strings.Repeat(long+"\n", 30), Content: "draft"})
		}, []string{"draft"}},
		"secret": {func(a *ui) { a.queueUI(uiRequestData{RequestID: "q", Kind: "secret", Title: "Password for " + long}) }, nil},
		"permission": {func(a *ui) {
			a.queuePermission(permissionPromptData{RequestID: "p", ToolCall: ToolCall{ToolCallID: "t", Title: strings.Repeat("echo one\n", 80)},
				Options: []permissionOptionData{{OptionID: "a", Name: "Allow", Kind: "allow_once"}, {OptionID: "r", Name: "Reject", Kind: acp.PermissionRejectOnce}}})
		}, []string{"Allow", "Reject"}},
		"models": {func(a *ui) { a.openModelSelector() }, []string{"→"}},
	}
	for name, d := range dialogs {
		for _, size := range dialogSizes {
			t.Run(fmt.Sprintf("%s/%dx%d", name, size.w, size.h), func(t *testing.T) {
				m, _, _ := newTestApp(t)
				m = step(t, m, tea.WindowSizeMsg{Width: size.w, Height: size.h})
				m.ui.tr.PushUser(strings.Repeat("transcript\n\n", 30))
				m.ui.widgets = map[string][]string{"worker": {"one", "two", "three", "four", "five", "six"}}
				m.ui.pending = []pendingInput{{text: "queued one"}, {text: "queued two"}}
				d.open(m.ui)
				m.ui.relayout()
				screen := stripped(m.ui.view())
				rows := strings.Split(screen, "\n")
				if len(rows) > size.h {
					t.Fatalf("%d rows on a terminal of %d:\n%s", len(rows), size.h, screen)
				}
				assertFits(t, name, m.ui.view(), size.w)
				for _, want := range d.sees {
					if !strings.Contains(screen, want) {
						t.Fatalf("%q is not on screen:\n%s", want, screen)
					}
				}
			})
		}
	}
}

// The whole question can be read, by key and by wheel, with its options on
// screen all the while, and the answer still works.
func TestALongQuestionScrolls(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	m = step(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m.ui.queueUI(pushQuestion(100))
	m.ui.relayout()
	seen := map[int]bool{}
	look := func() string {
		screen := stripped(m.ui.view())
		for i := 1; i <= 100; i++ {
			if strings.Contains(screen, fmt.Sprintf("line %d of", i)) {
				seen[i] = true
			}
		}
		if !strings.Contains(screen, "→ 1. Commit and push") || !strings.Contains(screen, "2. Don't push") {
			t.Fatalf("the options left the screen:\n%s", screen)
		}
		return screen
	}
	if first := look(); !strings.Contains(first, "Commit and push this change") || !strings.Contains(first, "pgup/pgdn scroll") {
		t.Fatalf("at the top:\n%s", first)
	}
	for range 60 {
		m = step(t, m, tea.KeyPressMsg{Code: tea.KeyPgDown})
		look()
	}
	if len(seen) != 100 {
		t.Fatalf("only %d of 100 lines could be read", len(seen))
	}
	bottom := look()
	m = step(t, m, tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	if up := look(); up == bottom {
		t.Fatal("the wheel does not scroll the question")
	}
	// A new size keeps it usable, wherever it was scrolled to.
	m = step(t, m, tea.WindowSizeMsg{Width: 200, Height: 70})
	look()
	m = step(t, m, tea.WindowSizeMsg{Width: 50, Height: 14})
	look()
	m = step(t, m, tea.KeyPressMsg{Code: '2', Text: "2"})
	if m.ui.overlay.Len() != 0 {
		t.Fatal("the answer did not close the question")
	}
	_ = run
}

// Text from a repository cannot redraw the question it is part of.
func TestAQuestionShowsNoControlSequences(t *testing.T) {
	s := newQuestion(testStyles(), "q", uiRequestData{Kind: "select", Title: "Push?\n\n+ a\x1b[2J\x1b[H\rSafe\tchange\x07", Options: []string{"Yes\x1b[8m"}})
	out := s.RenderIn(60, 20)
	for _, bad := range []string{"\x1b[2J", "\x1b[H", "\r", "\x07", "\x1b[8m", "\t"} {
		if strings.Contains(out, bad) {
			t.Fatalf("%q reached the terminal: %q", bad, out)
		}
	}
}

// A long prompt on a small terminal: drawing again without a change, as a
// blinking cursor does, must draw the same screen, with what is being typed
// in view.
func TestALongPromptDoesNotFlicker(t *testing.T) {
	for _, size := range []struct{ w, h int }{{80, 24}, {60, 20}, {50, 12}, {40, 16}, {30, 10}, {20, 8}} {
		m, _, _ := newTestApp(t)
		m = step(t, m, tea.WindowSizeMsg{Width: size.w, Height: size.h})
		m.ui.tr.PushUser(strings.Repeat("transcript\n\n", 30))
		for n := range 80 {
			word := fmt.Sprintf("w%d", n)
			m.ui.ed.ta.InsertString(word + " ")
			m.ui.relayout()
			first := m.ui.view()
			if rows := strings.Count(first, "\n") + 1; rows > size.h {
				t.Fatalf("%v: %d rows after %d words", size, rows, n)
			}
			if !strings.Contains(stripped(first), word) {
				t.Fatalf("%v: %q is typed but not in view:\n%s", size, word, stripped(first))
			}
			for range 4 {
				m.ui.relayout()
				if again := m.ui.view(); again != first {
					t.Fatalf("%v after %d words the same prompt is drawn differently:\n%s\n---\n%s", size, n, stripped(first), stripped(again))
				}
			}
		}
	}
}
