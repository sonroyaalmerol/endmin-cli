package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

// Images reach a message three ways: a file dropped on the terminal, which
// pastes its path; ctrl+v with an image on the clipboard; and a path pasted by
// hand. Each becomes an [Image #N] marker in the editor, and the images whose
// markers are still there when the message is sent go with it. In a terminal
// that speaks the kitty graphics protocol with Unicode placeholders, kitty
// and Ghostty, the transcript shows the image itself; elsewhere a line that
// names it.

const (
	imageMarkerFmt   = "[Image #%d]"
	clipboardWait    = 5 * time.Second
	maxImageCols     = 48
	maxImageRows     = 16 // the rows rowDiacritics can mark
	kittyChunk       = 4096
	kittyPlaceholder = '\U0010EEEE'
)

// attachment is an image waiting to go with the next message.
type attachment struct {
	n    int
	img  llm.Image
	name string
	w, h int
}

func (t attachment) marker() string { return fmt.Sprintf(imageMarkerFmt, t.n) }

func (t attachment) label() string {
	kind := strings.ToUpper(strings.TrimPrefix(t.img.MediaType, "image/"))
	return fmt.Sprintf("image %d: %s, %d×%d %s", t.n, t.name, t.w, t.h, kind)
}

type clipboardImageMsg struct {
	img llm.Image
	err error
}

// attach adds an image to the next message, with its marker at the cursor.
func (a *ui) attach(img llm.Image, name string) {
	a.imageSeq++
	t := attachment{n: a.imageSeq, img: img, name: name}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(img.Data)); err == nil {
		t.w, t.h = cfg.Width, cfg.Height
	}
	a.attachments = append(a.attachments, t)
	a.ed.ta.InsertString(t.marker())
}

// pastedImages attaches the images a paste names, when every path it holds
// is an image file: a drop. It says whether it did.
func (a *ui) pastedImages(text string) bool {
	paths := pastedPaths(text)
	if len(paths) == 0 {
		return false
	}
	images := make([]llm.Image, 0, len(paths))
	for _, path := range paths {
		if !llm.IsImageFile(path) {
			return false
		}
		img, err := llm.ReadImage(path)
		if err != nil {
			return false
		}
		images = append(images, img)
	}
	for i, img := range images {
		a.attach(img, filepath.Base(paths[i]))
	}
	return true
}

// pastedPaths are the paths of a paste: one per line, or separated by spaces,
// as terminals drop several files, with quotes, backslash escapes and
// file:// URLs undone.
func pastedPaths(text string) []string {
	var out []string
	var cur []rune
	quote := rune(0)
	escaped := false
	flush := func() {
		if len(cur) == 0 {
			return
		}
		path := string(cur)
		cur = cur[:0]
		if strings.HasPrefix(path, "file://") {
			if u, err := url.Parse(path); err == nil {
				path = u.Path
			}
		}
		if strings.HasPrefix(path, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				path = filepath.Join(home, path[2:])
			}
		}
		out = append(out, path)
	}
	for _, r := range strings.TrimSpace(text) {
		switch {
		case escaped:
			cur = append(cur, r)
			escaped = false
		case r == '\\' && quote != '\'':
			escaped = true
		case quote != 0 && r == quote:
			quote = 0
		case quote == 0 && (r == '\'' || r == '"'):
			quote = r
		case quote == 0 && (r == ' ' || r == '\n' || r == '\t' || r == '\r'):
			flush()
		default:
			cur = append(cur, r)
		}
	}
	flush()
	for _, path := range out {
		if info, err := os.Stat(path); err != nil || info.IsDir() {
			return nil
		}
	}
	return out
}

// pasteClipboardImage reads an image from the clipboard; the answer comes
// back as a clipboardImageMsg.
func pasteClipboardImage(ctx context.Context) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, clipboardWait)
		defer cancel()
		data, err := clipboardImage(ctx)
		if err != nil {
			return clipboardImageMsg{err: err}
		}
		img, err := llm.PrepareImage(data)
		return clipboardImageMsg{img: img, err: err}
	}
}

var errNoClipboardImage = errors.New("the clipboard holds no image")

// clipboardImage is the image on the clipboard, read with the tools the
// system has for it.
func clipboardImage(ctx context.Context) ([]byte, error) {
	run := func(name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).Output()
	}
	switch runtime.GOOS {
	case "darwin":
		file := filepath.Join(os.TempDir(), fmt.Sprintf("endmin-clip-%d.png", time.Now().UnixNano()))
		defer func() {
			if err := os.Remove(file); err != nil {
				return
			}
		}()
		script := `set f to open for access (POSIX file "` + file + `") with write permission
write (the clipboard as «class PNGf») to f
close access f`
		if _, err := run("osascript", "-e", script); err != nil {
			return nil, errNoClipboardImage
		}
		return os.ReadFile(file)
	case "windows":
		file := filepath.Join(os.TempDir(), fmt.Sprintf("endmin-clip-%d.png", time.Now().UnixNano()))
		defer func() {
			if err := os.Remove(file); err != nil {
				return
			}
		}()
		script := `Add-Type -AssemblyName System.Windows.Forms; $i = [Windows.Forms.Clipboard]::GetImage(); if ($i) { $i.Save('` + file + `') } else { exit 1 }`
		if _, err := run("powershell", "-NoProfile", "-Command", script); err != nil {
			return nil, errNoClipboardImage
		}
		return os.ReadFile(file)
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if types, err := run("wl-paste", "--list-types"); err == nil {
			for _, kind := range []string{"image/png", "image/jpeg", "image/webp", "image/gif"} {
				if bytes.Contains(types, []byte(kind)) {
					return run("wl-paste", "--no-newline", "--type", kind)
				}
			}
			return nil, errNoClipboardImage
		}
	}
	if targets, err := run("xclip", "-selection", "clipboard", "-t", "TARGETS", "-o"); err == nil {
		for _, kind := range []string{"image/png", "image/jpeg"} {
			if bytes.Contains(targets, []byte(kind)) {
				return run("xclip", "-selection", "clipboard", "-t", kind, "-o")
			}
		}
		return nil, errNoClipboardImage
	}
	return nil, errors.New("no clipboard tool for images: install wl-clipboard or xclip")
}

// keepSent keeps the images of a message sent to a running session until
// the session shows the message.
func (a *ui) keepSent(text string, attached []attachment) {
	if len(attached) == 0 {
		return
	}
	if a.sent == nil {
		a.sent = map[string][]attachment{}
	}
	a.sent[text] = attached
}

// toolAttachments are the images a tool showed the model, to show the user.
func (a *ui) toolAttachments(data core.ToolImagesData) []attachment {
	var out []attachment
	for _, sent := range data.Images {
		img, err := llm.DecodeImage(sent.MediaType, sent.Data)
		if err != nil {
			continue
		}
		a.imageSeq++
		t := attachment{n: a.imageSeq, img: img, name: "from " + data.Tool}
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(img.Data)); err == nil {
			t.w, t.h = cfg.Width, cfg.Height
		}
		out = append(out, t)
	}
	return out
}

// takeAttachments are the images whose markers text still holds; the rest
// are dropped, as the user took them out.
func (a *ui) takeAttachments(text string) []attachment {
	var out []attachment
	for _, t := range a.attachments {
		if strings.Contains(text, t.marker()) {
			out = append(out, t)
		}
	}
	a.attachments = nil
	return out
}

func images(list []attachment) []llm.Image {
	out := make([]llm.Image, len(list))
	for i, t := range list {
		out[i] = t.img
	}
	return out
}

// showImages puts the images of a sent message in the transcript, drawn when
// the terminal can.
func (a *ui) showImages(list []attachment) tea.Cmd {
	var cmds []tea.Cmd
	for _, t := range list {
		plain := "[" + t.label() + "]"
		if !kittyPlaceholders() || t.w == 0 || t.h == 0 {
			a.tr.PushNote(plain, "")
			continue
		}
		id := kittyIDs.Add(1)%0xFFFFFE + 1
		cols, rows := cellBox(t.w, t.h)
		cmds = append(cmds, tea.Raw(kittyTransmit(id, t.img, cols, rows)))
		a.tr.PushNote(plain, kittyGrid(id, cols, rows)+"\n"+a.st.Base.Dim.Render(plain))
	}
	return tea.Batch(cmds...)
}

// kittyPlaceholders says whether the terminal draws images placed with the
// kitty graphics protocol's Unicode placeholders. tmux passes neither.
func kittyPlaceholders() bool {
	if os.Getenv("TMUX") != "" {
		return false
	}
	term, program := os.Getenv("TERM"), strings.ToLower(os.Getenv("TERM_PROGRAM"))
	return os.Getenv("KITTY_WINDOW_ID") != "" || term == "xterm-kitty" || term == "xterm-ghostty" || program == "ghostty"
}

var kittyIDs atomic.Uint32

// cellBox is the cells an image takes, its aspect kept, with cells about
// twice as tall as they are wide.
func cellBox(w, h int) (cols, rows int) {
	cols = min(maxImageCols, max(w/10, 1))
	rows = max(cols*h/w/2, 1)
	if rows > maxImageRows {
		rows = maxImageRows
		cols = max(rows*2*w/h, 1)
	}
	return cols, rows
}

// kittyTransmit sends the image and a virtual placement of cols by rows
// cells, which placeholder cells then show.
func kittyTransmit(id uint32, img llm.Image, cols, rows int) string {
	data := img.Data
	if img.MediaType != "image/png" {
		if decoded, _, err := image.Decode(bytes.NewReader(img.Data)); err == nil {
			var buf bytes.Buffer
			if err := png.Encode(&buf, decoded); err == nil {
				data = buf.Bytes()
			}
		}
	}
	payload := llm.Image{Data: data}.Base64()
	var out base.TextBuffer
	for i := 0; i < len(payload); i += kittyChunk {
		end := min(i+kittyChunk, len(payload))
		more := 0
		if end < len(payload) {
			more = 1
		}
		if i == 0 {
			out.Addf("\x1b_Gf=100,a=t,t=d,i=%d,q=2,m=%d;%s\x1b\\", id, more, payload[i:end])
		} else {
			out.Addf("\x1b_Gm=%d;%s\x1b\\", more, payload[i:end])
		}
	}
	out.Addf("\x1b_Ga=p,U=1,i=%d,c=%d,r=%d,q=2\x1b\\", id, cols, rows)
	return out.String()
}

// rowDiacritics mark a placeholder cell's row, by the kitty protocol's
// table; the column of the cells after the first follows on its own.
var rowDiacritics = []rune{0x0305, 0x030D, 0x030E, 0x0310, 0x0312, 0x033D, 0x033E, 0x033F, 0x0346, 0x034A, 0x034B, 0x034C, 0x0350, 0x0351, 0x0352, 0x0357}

// kittyGrid is the placeholder cells that show image id, its id in the
// foreground color as the protocol says.
func kittyGrid(id uint32, cols, rows int) string {
	color := fmt.Sprintf("\x1b[38;2;%d;%d;%dm", (id>>16)&0xFF, (id>>8)&0xFF, id&0xFF)
	lines := make([]string, 0, rows)
	for r := 0; r < min(rows, len(rowDiacritics)); r++ {
		line := []rune(color)
		line = append(line, kittyPlaceholder, rowDiacritics[r], rowDiacritics[0])
		for c := 1; c < cols; c++ {
			line = append(line, kittyPlaceholder)
		}
		lines = append(lines, string(line)+"\x1b[39m")
	}
	return strings.Join(lines, "\n")
}
