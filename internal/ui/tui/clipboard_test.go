package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func TestLinuxClipboardLeavesAnEmptyClipboardToWlClipboardOrXclip(t *testing.T) {
	t.Setenv("WAYLAND_DISPLAY", "")
	noOutput := func(string, ...string) []byte { return nil }
	for _, tool := range []string{"wl-paste", "xclip"} {
		bin := t.TempDir()
		for _, file := range []string{tool, tool + ".exe"} {
			must.OK(t, os.WriteFile(filepath.Join(bin, file), nil, 0o700))
		}
		t.Setenv("PATH", bin)
		var reads int
		picture, text, err := linuxClipboard(noOutput, func() (string, error) {
			reads++
			return "stale", nil
		})
		if len(picture) != 0 || text != "" || !errors.Is(err, errClipboardEmpty) || reads != 0 {
			t.Errorf("%s: got picture %q, text %q, error %v, %d other reads, want errClipboardEmpty and no other read", tool, picture, text, err, reads)
		}
	}
}

func TestLinuxClipboardReadsTextWithoutWlClipboardOrXclip(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("WAYLAND_DISPLAY", "")
	noOutput := func(string, ...string) []byte { return nil }
	for _, c := range []struct {
		name    string
		read    string
		readErr error
		want    string
		wantErr error
	}{
		{name: "text", read: "copied", want: "copied"},
		{name: "empty", wantErr: errClipboardEmpty},
		{name: "unreadable", read: "partial", readErr: errors.New("no xsel"), wantErr: errNoClipboard},
	} {
		picture, text, err := linuxClipboard(noOutput, func() (string, error) { return c.read, c.readErr })
		if len(picture) != 0 || text != c.want || !errors.Is(err, c.wantErr) {
			t.Errorf("%s: got picture %q, text %q, error %v, want text %q and error %v", c.name, picture, text, err, c.want, c.wantErr)
		}
	}
}

func TestOnlyALocalSessionOutsideLinuxCopiesWithTheSystemTool(t *testing.T) {
	for _, c := range []struct {
		goos string
		set  string
		want bool
	}{
		{goos: "darwin", want: true},
		{goos: "windows", want: true},
		{goos: "linux", want: false},
		{goos: "darwin", set: "SSH_CONNECTION", want: false},
		{goos: "windows", set: "SSH_TTY", want: false},
	} {
		got := copiesWithSystemTool(c.goos, func(name string) string {
			if name == c.set {
				return "set"
			}
			return ""
		})
		if got != c.want {
			t.Errorf("%s with %q set: got %v, want %v", c.goos, c.set, got, c.want)
		}
	}
}

func messagesOf(cmd tea.Cmd) []tea.Msg {
	msg := cmd()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		return []tea.Msg{msg}
	}
	var messages []tea.Msg
	for _, one := range batch {
		messages = append(messages, messagesOf(one)...)
	}
	return messages
}

func TestCopyOverSSHGoesOnlyThroughTheTerminal(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_TTY", "/dev/pts/1")
	var copied []string
	m := New(t.Context(), Options{Screen: &far{}, Copy: func(_ context.Context, text string) error {
		copied = append(copied, text)
		return nil
	}})
	got := messagesOf(m.copyText("hello"))
	if want := []tea.Msg{tea.SetClipboard("hello")()}; !slices.Equal(got, want) {
		t.Errorf("got messages %#v, want only the terminal's %#v because the system tool is on the remote machine", got, want)
	}
	if len(copied) != 0 {
		t.Errorf("got system copies %q, want none because the system tool is on the remote machine", copied)
	}
}

func TestACopyWithTheSystemToolAlsoGoesThroughTheTerminal(t *testing.T) {
	var copied []string
	m := New(t.Context(), Options{Screen: &far{}, Copy: func(_ context.Context, text string) error {
		copied = append(copied, text)
		return nil
	}})
	m.systemCopy = true
	got := messagesOf(m.copyText("hello"))
	if want := tea.SetClipboard("hello")(); !slices.Contains(got, want) {
		t.Errorf("got messages %#v, want the terminal's %#v among them as it reaches the user's machine", got, want)
	}
	if !slices.Equal(copied, []string{"hello"}) {
		t.Errorf("got system copies %q, want hello as not every terminal takes a copy", copied)
	}
}

func TestCtrlVWithoutAClipboardToolAsksTheTerminal(t *testing.T) {
	tm := newTerm(t, nil)
	cmd := tm.update(clipboardMsg{err: errNoClipboard})
	if cmd == nil || cmd() != tea.ReadClipboard() || tm.note != "" {
		t.Errorf("got command %v and note %q, want a read of the terminal's clipboard and no note", cmd != nil, tm.note)
	}
}

func TestWhatTheTerminalReadFromItsClipboardGoesIntoTheMessage(t *testing.T) {
	tm := newTerm(t, nil)
	tm.send(tea.ClipboardMsg{Content: strings.Repeat("long ", 2000)})
	if len(tm.attachments) != 1 {
		t.Errorf("got %d attachments, want the long text attached as a paste is", len(tm.attachments))
	}
}

func TestWhatTheTerminalReadFromItsClipboardAnswersAQuestionAsText(t *testing.T) {
	tm := newTerm(t, nil)
	tm.show(put(view.Dialog, view.Node{ID: "d1", Kind: view.Field, Label: "The key", Open: true}))
	long := strings.Repeat("k", longPasteBytes+1)
	tm.send(tea.ClipboardMsg{Content: long})
	if tm.ed.value() != long || len(tm.attachments) != 0 {
		t.Errorf("got %d bytes and %d attachments, want the whole text in the answer because a question takes no attachment", len(tm.ed.value()), len(tm.attachments))
	}
}
