package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func envOf(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

func TestANotificationIsInTheTerminalsOwnWay(t *testing.T) {
	cases := []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"TERM": "xterm-kitty"}, "\x1b]99;i=endmin:d=0;s · endmin\a\x1b]99;i=endmin:p=body;Done\a"},
		{map[string]string{"TERM_PROGRAM": "ghostty"}, "\x1b]777;notify;s · endmin;Done\a"},
		{map[string]string{"TERM_PROGRAM": "iTerm.app"}, "\x1b]9;s · endmin: Done\a"},
		{map[string]string{"TERM": "xterm-256color"}, "\a"},
	}
	for _, c := range cases {
		if got := detectTerminal(envOf(c.env)).notification("s · endmin", "Done"); got != c.want {
			t.Errorf("%v: %q, want %q", c.env, got, c.want)
		}
	}
	inTmux := detectTerminal(envOf(map[string]string{"TMUX": "/tmp/tmux", "GHOSTTY_RESOURCES_DIR": "/x"})).notification("a", "b")
	if !strings.HasPrefix(inTmux, "\x1bPtmux;") {
		t.Errorf("inside tmux: %q", inTmux)
	}
	if got := detectTerminal(envOf(map[string]string{"TERM_PROGRAM": "ghostty"})).notification("a;\x1b]b", "c\ad"); got != "\x1b]777;notify;a, ]b;c d\a" {
		t.Errorf("a title that would break the sequence: %q", got)
	}
}

func TestTheTerminalIsToldWhatGoesOn(t *testing.T) {
	tm := newTerm(t, nil)
	tm.show(view.Patch{Op: view.Effect, Do: view.Title, Text: "s · endmin"})
	check := func(state tea.ProgramState, bar tea.ProgressBarState, title string) {
		t.Helper()
		v := tm.View()
		if v.ProgramStatus == nil || v.ProgramStatus.State != state {
			t.Errorf("status %+v, want %v", v.ProgramStatus, state)
		}
		if got := tea.ProgressBarNone; v.ProgressBar != nil {
			got = v.ProgressBar.State
			if got != bar {
				t.Errorf("progress %v, want %v", got, bar)
			}
		} else if bar != tea.ProgressBarNone {
			t.Errorf("no progress, want %v", bar)
		}
		if v.WindowTitle != title {
			t.Errorf("title %q, want %q", v.WindowTitle, title)
		}
	}
	check(tea.ProgramStateIdle, tea.ProgressBarNone, "s · endmin")
	tm.show(view.Patch{Op: view.Put, Slot: view.Doing, Nodes: []view.Node{{Kind: view.Status, State: view.Running}}})
	check(tea.ProgramStateWorking, tea.ProgressBarIndeterminate, "✳ s · endmin")
	tm.show(view.Patch{Op: view.Put, Slot: view.Doing, Nodes: []view.Node{{Kind: view.Status, State: view.Waiting, Label: "Waiting for your answer"}}})
	check(tea.ProgramStateBlocked, tea.ProgressBarWarning, "? s · endmin")
	tm.show(view.Patch{Op: view.Put, Slot: view.Doing})
	check(tea.ProgramStateDone, tea.ProgressBarNone, "s · endmin")
	tm.send(tea.KeyPressMsg{Code: 'x', Text: "x"})
	check(tea.ProgramStateIdle, tea.ProgressBarNone, "s · endmin")
}

func TestANotificationWaitsForTheUserToLookAway(t *testing.T) {
	tm := newTerm(t, nil)
	notify := view.Patch{Op: view.Effect, Do: view.Notify, Text: "Done"}
	raw := func() bool {
		cmd := tm.apply([]view.Patch{notify})
		if cmd == nil {
			return false
		}
		_, ok := cmd().(tea.RawMsg)
		if !ok {
			// apply batches what it does.
			for _, one := range cmd().(tea.BatchMsg) {
				if one != nil {
					if _, ok := one().(tea.RawMsg); ok {
						return true
					}
				}
			}
		}
		return ok
	}
	if !raw() {
		t.Error("not told while focus is unknown")
	}
	tm.send(tea.FocusMsg{})
	if raw() {
		t.Error("told while the user looks")
	}
	tm.send(tea.BlurMsg{})
	if !raw() {
		t.Error("not told once the user looked away")
	}
}
