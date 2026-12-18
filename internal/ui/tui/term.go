package tui

import (
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// notifier is how the terminal shows a desktop notification.
type notifier int

const (
	notifyBell notifier = iota
	notifyOSC9
	notifyOSC99
	notifyOSC777
)

type terminal struct {
	notifier notifier
	// tmux passes a sequence on to the terminal it runs in only when wrapped.
	tmux bool
}

func detectTerminal(getenv func(string) string) terminal {
	t := terminal{tmux: getenv("TMUX") != ""}
	term, program := getenv("TERM"), getenv("TERM_PROGRAM")
	switch {
	case getenv("KITTY_WINDOW_ID") != "" || term == "xterm-kitty":
		t.notifier = notifyOSC99
	case program == "ghostty" || getenv("GHOSTTY_RESOURCES_DIR") != "" || term == "xterm-ghostty",
		program == "WezTerm" || getenv("WEZTERM_EXECUTABLE") != "" || term == "wezterm",
		strings.HasPrefix(term, "foot"), strings.HasPrefix(term, "rxvt"):
		t.notifier = notifyOSC777
	case program == "iTerm.app" || getenv("LC_TERMINAL") == "iTerm2":
		t.notifier = notifyOSC9
	}
	return t
}

func (t terminal) notification(title, body string) string {
	title, body = printable(title), printable(body)
	var seq string
	switch t.notifier {
	case notifyOSC9:
		seq = ansi.Notify(title + ": " + body)
	case notifyOSC99:
		seq = ansi.DesktopNotification(title, "i=endmin", "d=0") + ansi.DesktopNotification(body, "i=endmin", "p=body")
	case notifyOSC777:
		seq = "\x1b]777;notify;" + strings.ReplaceAll(title, ";", ",") + ";" + body + "\x07"
	default:
		return "\a"
	}
	if t.tmux {
		return ansi.TmuxPassthrough(seq)
	}
	return seq
}

// printable is s without what would end or break a sequence.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return ' '
		}
		return r
	}, s)
}

// notify shows text unless the terminal is known to be in front of the user.
func (a *ui) notify(text string) tea.Cmd {
	if a.focused {
		return nil
	}
	return tea.Raw(a.term.notification(a.scr.Title, text))
}

// status is what the terminal shows of the work beside the screen: a
// progress bar and a Program Status report.
func (a *ui) status() (*tea.ProgressBar, *tea.ProgramStatus) {
	if a.quitting {
		return nil, nil
	}
	ps := &tea.ProgramStatus{App: "endmin", Title: a.scr.Title, State: tea.ProgramStateIdle}
	doing := a.doing()
	switch doing.State {
	case view.Running, view.Quiet:
		ps.State = tea.ProgramStateWorking
		return tea.NewProgressBar(tea.ProgressBarIndeterminate, 0), ps
	case view.Waiting:
		ps.State, ps.Kind, ps.Message = tea.ProgramStateBlocked, tea.ProgramStatusKindQuestion, doing.Label
		return tea.NewProgressBar(tea.ProgressBarWarning, 100), ps
	}
	if a.finished {
		ps.State = tea.ProgramStateDone
	}
	return nil, ps
}

// windowTitle marks the daemon's title while there is work, so a tab in the
// background shows it.
func (a *ui) windowTitle() string {
	switch a.doing().State {
	case view.Running, view.Quiet:
		return "✳ " + a.scr.Title
	case view.Waiting:
		return "? " + a.scr.Title
	}
	return a.scr.Title
}

var envTerminal = detectTerminal(os.Getenv)
