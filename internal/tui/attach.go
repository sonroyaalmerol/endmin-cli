package tui

import (
	"bytes"
	"fmt"
	"image"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

// What is dropped on the terminal or pasted does not all go into the message
// as text. An image, a file or folder, and a text too long to be worth its
// tokens each become a marker in the input, such as [File #2: report.pdf],
// and a line above the input says what the marker stands for. What still has
// its marker when the message is sent goes with it: an image as an image,
// the rest as a reference the agent reads from as it needs. Pasting the same
// thing again puts the text itself in, and backspace takes a marker out whole.

const (
	// A paste longer than either is attached rather than put in.
	longPasteBytes = 4000
	longPasteLines = 60
	// longestDrop bounds what is looked at as a list of dropped files.
	longestDrop = 32 << 10
	// keptAttachments are the sent ones kept for a message that is sent
	// again from the history or comes back from the queue.
	keptAttachments = 20
	markerNameRunes = 40
)

type attachmentKind int

const (
	attachedImage attachmentKind = iota
	attachedFile
	attachedFolder
	attachedText
)

// attachment waits to go with a message.
type attachment struct {
	n    int
	kind attachmentKind
	name string
	// img, w and h are an image's.
	img  llm.Image
	w, h int
	// path is a file's or folder's, size the bytes of either or of text.
	path string
	size int64
	text string
	// pasted is what was pasted, for pasting it again.
	pasted string
}

func (t attachment) marker() string {
	switch t.kind {
	case attachedFile:
		return fmt.Sprintf("[File #%d: %s]", t.n, t.name)
	case attachedFolder:
		return fmt.Sprintf("[Folder #%d: %s]", t.n, t.name)
	case attachedText:
		return fmt.Sprintf("[Pasted text #%d: %s]", t.n, lineCount(t.text))
	}
	return fmt.Sprintf("[Image #%d]", t.n)
}

// label says what the marker stands for, with at most room characters of a
// path: its end, which says what it is. 0 is all of it.
func (t attachment) label(room int) string {
	path := t.path
	if runes := []rune(path); room > 0 && len(runes) > room {
		path = "…" + string(runes[len(runes)-room+1:])
	}
	switch t.kind {
	case attachedFile:
		return fmt.Sprintf("file %d: %s, %s", t.n, path, byteText(t.size))
	case attachedFolder:
		return fmt.Sprintf("folder %d: %s", t.n, path)
	case attachedText:
		return fmt.Sprintf("pasted text %d: %s, %s, starts “%s”", t.n, lineCount(t.text), byteText(t.size), firstWords(t.text))
	}
	return fmt.Sprintf("image %d: %s, %d×%d %s", t.n, t.name, t.w, t.h, strings.ToUpper(strings.TrimPrefix(t.img.MediaType, "image/")))
}

func lineCount(text string) string {
	if n := strings.Count(strings.TrimRight(text, "\n"), "\n") + 1; n > 1 {
		return fmt.Sprintf("%d lines", n)
	}
	return fmt.Sprintf("%d characters", utf8.RuneCountInString(text))
}

func byteText(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

// firstWords is how a text starts, on one line, to know it by.
func firstWords(text string) string {
	if len(text) > 400 {
		text = strings.ToValidUTF8(text[:400], "")
	}
	line := strings.Join(strings.Fields(shownText(text)), " ")
	if runes := []rune(line); len(runes) > 40 {
		line = string(runes[:40]) + "…"
	}
	return line
}

func markerName(name string) string {
	name = strings.NewReplacer("[", "(", "]", ")").Replace(strings.Join(strings.Fields(shownText(name)), " "))
	if runes := []rune(name); len(runes) > markerNameRunes {
		// The end of a name says what it is.
		name = string(runes[:markerNameRunes-13]) + "…" + string(runes[len(runes)-12:])
	}
	return name
}

// attach adds t to the next message, with its marker at the cursor.
func (a *ui) attach(t attachment) {
	a.attachSeq++
	t.n = a.attachSeq
	a.attachments = append(a.attachments, t)
	a.ed.insert(t.marker())
}

func (a *ui) attachImage(img llm.Image, name, pasted string) {
	a.attach(withSize(attachment{img: img, name: name, pasted: pasted}))
}

func withSize(t attachment) attachment {
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(t.img.Data)); err == nil {
		t.w, t.h = cfg.Width, cfg.Height
	}
	return t
}

// paste puts what was pasted or dropped into the message, as text or as an
// attachment.
func (a *ui) paste(text string) {
	defer a.refreshCompletion()
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	if a.pasteWhole(text) || a.pasteFiles(text) {
		return
	}
	if len(text) > longPasteBytes || strings.Count(text, "\n") >= longPasteLines {
		a.attach(attachment{kind: attachedText, text: text, size: int64(len(text)), pasted: text})
		return
	}
	a.ed.insert(text)
}

// pasteWhole puts the text of an attachment in place of its marker when the
// same thing is pasted again.
func (a *ui) pasteWhole(text string) bool {
	for i, t := range a.attachments {
		at := strings.Index(a.ed.value(), t.marker())
		if t.pasted == "" || t.pasted != text || at < 0 {
			continue
		}
		value := a.ed.value()
		a.ed.setValueAt(value[:at]+text+value[at+len(t.marker()):], at+len(text))
		a.attachments = slices.Delete(a.attachments, i, i+1)
		return true
	}
	return false
}

// pasteFiles attaches the files a paste names, when that is all it holds.
func (a *ui) pasteFiles(text string) bool {
	paths := pastedPaths(text)
	for i, path := range paths {
		if i > 0 {
			a.ed.insert(" ")
		}
		pasted := ""
		if len(paths) == 1 {
			pasted = text
		}
		if llm.IsImageFile(path) {
			if img, err := llm.ReadImage(path); err == nil {
				a.attachImage(img, filepath.Base(path), pasted)
				continue
			}
		}
		t := attachment{kind: attachedFile, name: markerName(filepath.Base(path)), path: path, pasted: pasted}
		if info, err := os.Stat(path); err == nil {
			t.size = info.Size()
			if info.IsDir() {
				t.kind = attachedFolder
			}
		}
		a.attach(t)
	}
	return len(paths) > 0
}

// pastedPaths are the files and folders of a paste that is a list of their
// full paths: one per line, or separated by spaces, as terminals drop
// several, with quotes, backslash escapes and file:// URLs undone. None when
// anything else is in it, so a sentence that names a file stays text.
func pastedPaths(text string) []string {
	if len(text) > longestDrop {
		return nil
	}
	// A path by itself may have spaces that nothing escapes.
	if path, ok := fullPath(strings.TrimSpace(text)); ok {
		return []string{path}
	}
	var out []string
	var cur []rune
	quote := rune(0)
	escaped, listed := false, true
	flush := func() {
		if len(cur) == 0 {
			return
		}
		path, ok := fullPath(string(cur))
		cur, listed = cur[:0], listed && ok
		out = append(out, path)
	}
	for _, r := range strings.TrimSpace(text) {
		switch {
		case escaped:
			cur = append(cur, r)
			escaped = false
		case r == '\\' && quote != '\'' && runtime.GOOS != "windows":
			escaped = true
		case quote != 0 && r == quote:
			quote = 0
		case quote == 0 && (r == '\'' || r == '"'):
			quote = r
		case quote == 0 && (r == ' ' || r == '\n' || r == '\t'):
			if flush(); !listed {
				return nil
			}
		default:
			cur = append(cur, r)
		}
	}
	if flush(); !listed {
		return nil
	}
	return out
}

// fullPath is the file or folder that text names by its full path.
func fullPath(text string) (string, bool) {
	if strings.ContainsAny(text, "\n\x00") {
		return "", false
	}
	if strings.HasPrefix(text, "file://") {
		u, err := url.Parse(text)
		if err != nil {
			return "", false
		}
		text = u.Path
		if runtime.GOOS == "windows" {
			text = filepath.FromSlash(strings.TrimPrefix(text, "/"))
		}
	}
	if strings.HasPrefix(text, "~/") || runtime.GOOS == "windows" && strings.HasPrefix(text, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		text = filepath.Join(home, text[2:])
	}
	if !filepath.IsAbs(text) || filepath.Dir(text) == text {
		return "", false
	}
	_, err := os.Stat(text)
	return filepath.Clean(text), err == nil
}

// deleteMarker takes out the whole marker in front of the cursor, as it
// stands for one thing.
func (a *ui) deleteMarker() bool {
	if len(a.attachments) == 0 {
		return false
	}
	value, at := a.ed.value(), a.ed.cursorOffset()
	for i, t := range a.attachments {
		if before, ok := strings.CutSuffix(value[:at], t.marker()); ok {
			a.ed.setValueAt(before+value[at:], len(before))
			a.attachments = slices.Delete(a.attachments, i, i+1)
			return true
		}
	}
	return false
}

// attachmentView says what the last marker in the input stands for, so that
// nobody has to wonder whether the right thing was pasted.
func (a *ui) attachmentView() string {
	if len(a.attachments) == 0 {
		return ""
	}
	value := a.ed.value()
	var shown []attachment
	for _, t := range a.attachments {
		if strings.Contains(value, t.marker()) {
			shown = append(shown, t)
		}
	}
	if len(shown) == 0 {
		return ""
	}
	last := shown[len(shown)-1]
	content := a.lay.Content()
	what := last.label(max(content-70, 24)) // room for its size and a hint
	line := "⎘ " + what
	if len(shown) > 1 {
		line = fmt.Sprintf("⎘ %d attached · %s", len(shown), what)
	}
	// What cannot be found out by trying comes first when space is short.
	var hints []string
	switch {
	case last.kind == attachedText:
		hints = append(hints, "paste again for the text itself", "sent as a reference")
	case last.kind != attachedImage:
		hints = append(hints, "sent as a reference")
	}
	if last.kind != attachedText && last.pasted != "" {
		hints = append(hints, "paste again for the path itself")
	}
	hints = append(hints, "backspace removes it")
	for _, hint := range hints {
		if ansi.StringWidth(line)+ansi.StringWidth(hint)+3 > content {
			break
		}
		line += " · " + hint
	}
	return Indent(a.st.Base.Dim.Render(Fit(line, content)), Gutter)
}

// takeAttachments are those whose markers text still holds; the rest are
// dropped, as the user took them out. A message sent before, from the history
// or back from the queue, finds what it had.
func (a *ui) takeAttachments(text string) []attachment {
	var out []attachment
	for _, t := range append(a.attachments, a.attached...) {
		if strings.Contains(text, t.marker()) && !slices.ContainsFunc(out, func(o attachment) bool { return o.n == t.n }) {
			out = append(out, t)
		}
	}
	a.attachments = nil
	for _, t := range out {
		if !slices.ContainsFunc(a.attached, func(o attachment) bool { return o.n == t.n }) {
			a.attached = append(a.attached, t)
		}
	}
	if extra := len(a.attached) - keptAttachments; extra > 0 {
		a.attached = slices.Delete(a.attached, 0, extra)
	}
	return out
}

// attached is list as the run takes it.
func attached(list []attachment) core.Attached {
	var out core.Attached
	for _, t := range list {
		switch t.kind {
		case attachedImage:
			out.Images = append(out.Images, t.img)
		case attachedText:
			out.Files = append(out.Files, core.Attachment{Label: t.marker(), Name: "pasted.txt", Content: t.text})
		default:
			out.Files = append(out.Files, core.Attachment{Label: t.marker(), Path: t.path})
		}
	}
	return out
}

// keepSent keeps what goes with a message sent to a running session until
// the session shows the message.
func (a *ui) keepSent(text string, list []attachment) {
	if len(list) == 0 {
		return
	}
	if a.sent == nil {
		a.sent = map[string][]attachment{}
	}
	a.sent[text] = list
}

// showAttached says in the transcript what went with a message, and draws
// images when the terminal can.
func (a *ui) showAttached(list []attachment) tea.Cmd {
	var cmds []tea.Cmd
	for _, t := range list {
		plain := "[" + t.label(0) + "]"
		if t.kind != attachedImage || !kittyPlaceholders() || t.w == 0 || t.h == 0 {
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

// toolAttachments are the images a tool showed the model, to show the user.
func (a *ui) toolAttachments(data core.ToolImagesData) []attachment {
	var out []attachment
	for _, sent := range data.Images {
		img, err := llm.DecodeImage(sent.MediaType, sent.Data)
		if err != nil {
			continue
		}
		a.attachSeq++
		out = append(out, withSize(attachment{n: a.attachSeq, img: img, name: "from " + data.Tool}))
	}
	return out
}
