package tui

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLinuxClipboardLeavesAnEmptyClipboardToWlClipboardOrXclip(t *testing.T) {
	t.Setenv("WAYLAND_DISPLAY", "")
	noOutput := func(string, ...string) []byte { return nil }
	for _, tool := range []string{"wl-paste", "xclip"} {
		bin := t.TempDir()
		for _, file := range []string{tool, tool + ".exe"} {
			if err := os.WriteFile(filepath.Join(bin, file), nil, 0o700); err != nil {
				t.Fatal(err)
			}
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
