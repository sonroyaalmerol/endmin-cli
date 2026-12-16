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

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/programs"
)

// A terminal only pastes text. ctrl+v asks the system for what else may be
// on the clipboard, with the tools it has for it: files copied in a file
// manager, then an image, then text.

const clipboardWait = 5 * time.Second

// clipboardMsg is what ctrl+v found: an image, or text to paste.
type clipboardMsg struct {
	img  llm.Image
	text string
	err  error
}

var (
	errClipboardEmpty = errors.New("the clipboard is empty")
	errNoClipboard    = errors.New("the clipboard cannot be read for files and images without wl-clipboard or xclip")
)

func readClipboard(ctx context.Context) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, clipboardWait)
		defer cancel()
		picture, text, err := clipboardContent(ctx)
		if err != nil || len(picture) == 0 {
			return clipboardMsg{text: text, err: err}
		}
		img, err := llm.PrepareImage(picture)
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
			return nil, strings.TrimSpace(base.View(files)), nil
		}
		picture = saved(func(file string) []byte {
			return run("osascript", "-e", `set f to open for access (POSIX file "`+file+`") with write permission
write (the clipboard as «class PNGf») to f
close access f`)
		})
		text = base.Own(run("pbpaste"))
	case "windows":
		// What it prints is in an old code page unless told otherwise.
		ps := func(script string) []byte {
			return run("powershell", "-NoProfile", "-Command", "[Console]::OutputEncoding = [Text.Encoding]::UTF8; "+script)
		}
		if files := ps(`Get-Clipboard -Format FileDropList | ForEach-Object { '"' + $_.FullName + '"' }`); len(bytes.TrimSpace(files)) > 0 {
			return nil, strings.TrimSpace(base.View(files)), nil
		}
		picture = saved(func(file string) []byte {
			return ps(`Add-Type -AssemblyName System.Windows.Forms; $i = [Windows.Forms.Clipboard]::GetImage(); if ($i) { $i.Save('` + strings.ReplaceAll(file, "'", "''") + `') } else { exit 1 }`)
		})
		text = strings.TrimSuffix(base.Own(ps(`Get-Clipboard -Raw`)), "\r\n")
	default:
		return linuxClipboard(run)
	}
	if len(picture) == 0 && text == "" {
		return nil, "", errClipboardEmpty
	}
	return picture, text, nil
}

// linuxClipboard reads the Wayland clipboard, or the X11 one.
func linuxClipboard(run func(name string, args ...string) []byte) ([]byte, string, error) {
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
		return nil, "", errNoClipboard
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
		for line := range strings.Lines(base.View(read("text/uri-list"))) {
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
			if data := read(kind); len(data) > 0 {
				return data, "", nil
			}
		}
	}
	for _, kind := range []string{"text/plain;charset=utf-8", "UTF8_STRING", "text/plain", "STRING"} {
		if has(kind) {
			if text := read(kind); len(text) > 0 {
				return nil, base.Own(text), nil
			}
		}
	}
	return nil, "", fmt.Errorf("%w of what can be pasted", errClipboardEmpty)
}

// clipboardToolMsg says an install of a clipboard tool ended.
type clipboardToolMsg struct{ err error }

// offerClipboardTool offers to install what reads the clipboard here.
func (a *ui) offerClipboardTool() tea.Cmd {
	name := "xclip"
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		name = "wl-paste"
	} else if os.Getenv("DISPLAY") == "" {
		a.notice("info", "paste: there is no desktop here to read a clipboard of; paste with the terminal's own shortcut, or drop the file")
		return a.commitCmd()
	}
	program, _ := programs.Find(name)
	command, ok := program.Install(programs.Here())
	if !ok {
		a.notice("info", "paste: "+errNoClipboard.Error()+"; get it from "+program.Page)
		return a.commitCmd()
	}
	a.choose("Reading files and images from the clipboard takes "+name+". Run this in the terminal?\n\n"+command.String(),
		[]DialogItem{{ID: "run", Label: "Run it"}, {ID: "no", Label: "Not now"}}, false, func(item DialogItem) tea.Cmd {
			if item.ID != "run" {
				return nil
			}
			argv := command.Run()
			return tea.ExecProcess(exec.Command(argv[0], argv[1:]...), func(err error) tea.Msg { return clipboardToolMsg{err: err} })
		})
	return nil
}
