package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/atotto/clipboard"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/desktop"
)

// A terminal only pastes text. ctrl+v asks the system for what else may be
// on the clipboard, with the tools it has for it: files copied in a file
// manager, then an image, then text.

const clipboardWait = 5 * time.Second

// clipboardMsg is what ctrl+v found: an image, or text to paste.
type clipboardMsg struct {
	img  picture
	text string
	err  error
}

var (
	errClipboardEmpty = errors.New("the clipboard is empty")
	errNoClipboard    = errors.New("the clipboard cannot be read for files and images without wl-clipboard or xclip")
)

func copiesWithSystemTool(goos string, env func(string) string) bool {
	return goos != "linux" && !desktop.OverSSH(env)
}

func readClipboard(ctx context.Context) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, clipboardWait)
		defer cancel()
		imageBytes, text, err := clipboardContent(ctx)
		if err != nil || len(imageBytes) == 0 {
			return clipboardMsg{text: text, err: err}
		}
		img, err := newPicture(imageBytes)
		return clipboardMsg{img: img, err: err}
	}
}

func clipboardContent(ctx context.Context) (picture []byte, text string, err error) {
	run := func(name string, args ...string) []byte {
		out, err := exec.CommandContext(ctx, name, args...).Output()
		if err != nil {
			return nil
		}
		return out
	}
	// saved is the image a script writes to a file it is given.
	saved := func(script func(file string) []byte) []byte {
		dir, err := os.MkdirTemp("", "endmin-clip-")
		if err != nil {
			return nil
		}
		file := filepath.Join(dir, "clip.png")
		script(file)
		data, err := os.ReadFile(file)
		if removeErr := os.RemoveAll(dir); err != nil || removeErr != nil {
			return nil
		}
		return data
	}
	switch runtime.GOOS {
	case "darwin":
		if files := run("osascript", "-e", `POSIX path of (the clipboard as «class furl»)`); len(files) > 0 {
			return nil, strings.TrimSpace(borrow.View(files)), nil
		}
		picture = saved(func(file string) []byte {
			return run("osascript", "-e", `set f to open for access (POSIX file "`+file+`") with write permission
write (the clipboard as «class PNGf») to f
close access f`)
		})
		text = borrow.Own(run("pbpaste"))
	case "windows":
		// What it prints is in an old code page unless told otherwise.
		ps := func(script string) []byte {
			return run("powershell", "-NoProfile", "-Command", "[Console]::OutputEncoding = [Text.Encoding]::UTF8; "+script)
		}
		if files := ps(`Get-Clipboard -Format FileDropList | ForEach-Object { '"' + $_.FullName + '"' }`); len(bytes.TrimSpace(files)) > 0 {
			return nil, strings.TrimSpace(borrow.View(files)), nil
		}
		picture = saved(func(file string) []byte {
			return ps(`Add-Type -AssemblyName System.Windows.Forms; $i = [Windows.Forms.Clipboard]::GetImage(); if ($i) { $i.Save('` + strings.ReplaceAll(file, "'", "''") + `') } else { exit 1 }`)
		})
		if read, err := clipboard.ReadAll(); err == nil {
			text = read
		}
	default:
		return linuxClipboard(run, clipboard.ReadAll)
	}
	if len(picture) == 0 && text == "" {
		return nil, "", errClipboardEmpty
	}
	return picture, text, nil
}

// linuxClipboard reads the Wayland clipboard, or the X11 one.
func linuxClipboard(run func(name string, args ...string) []byte, readText func() (string, error)) ([]byte, string, error) {
	var types []byte
	var read func(kind string) []byte
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		types = run("wl-paste", "--list-types")
		read = func(kind string) []byte { return run("wl-paste", "--no-newline", "--type", kind) }
	}
	if len(types) == 0 {
		types = run("xclip", "-selection", "clipboard", "-t", "TARGETS", "-o")
		read = func(kind string) []byte { return run("xclip", "-selection", "clipboard", "-t", kind, "-o") }
	}
	if len(types) == 0 {
		for _, tool := range []string{"wl-paste", "xclip"} {
			if _, err := exec.LookPath(tool); err == nil {
				return nil, "", errClipboardEmpty
			}
		}
		text, err := readText()
		if err != nil {
			return nil, "", errNoClipboard
		}
		if text == "" {
			return nil, "", errClipboardEmpty
		}
		return nil, text, nil
	}
	has := func(kind string) bool {
		for line := range bytes.Lines(types) {
			if string(bytes.TrimSpace(line)) == kind {
				return true
			}
		}
		return false
	}
	if has("text/uri-list") {
		var files []string
		for line := range strings.Lines(borrow.View(read("text/uri-list"))) {
			if line = strings.TrimSpace(line); strings.HasPrefix(line, "file://") {
				files = append(files, line)
			}
		}
		if len(files) > 0 {
			return nil, strings.Join(files, "\n"), nil
		}
	}
	for _, kind := range []string{"image/png", "image/jpeg", "image/webp", "image/gif"} {
		if has(kind) {
			if pastedImage := read(kind); len(pastedImage) > 0 {
				return pastedImage, "", nil
			}
		}
	}
	for _, kind := range []string{"text/plain;charset=utf-8", "UTF8_STRING", "text/plain", "STRING"} {
		if has(kind) {
			if text := read(kind); len(text) > 0 {
				return nil, borrow.Own(text), nil
			}
		}
	}
	return nil, "", fmt.Errorf("%w of what can be pasted", errClipboardEmpty)
}
