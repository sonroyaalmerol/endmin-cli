package tui

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

func writePNG(t *testing.T, path string, w, h int) {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestADroppedImageGoesWithTheMessage(t *testing.T) {
	m, backend, _ := newTestApp(t)
	shot := filepath.Join(t.TempDir(), "shot.png")
	writePNG(t, shot, 300, 200)
	m.ed.setValue("what is wrong here? ")
	m = step(t, m, tea.PasteMsg{Content: shot})
	if got := m.ed.value(); got != "what is wrong here? [Image #1]" {
		t.Fatalf("editor = %q", got)
	}
	m = step(t, m, tea.PasteMsg{Content: "plain text"})
	if !strings.HasSuffix(m.ed.value(), "plain text") {
		t.Fatalf("a text paste = %q", m.ed.value())
	}
	m = step(t, m, enterKey())
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.startCalls) != 1 || len(backend.startCalls[0].Images) != 1 || backend.startCalls[0].Images[0].MediaType != "image/png" {
		t.Fatalf("start calls = %+v", backend.startCalls)
	}
	if text := ansi.Strip(m.tr.Render(100)); !strings.Contains(text, "image 1: shot.png, 300×200 PNG") {
		t.Fatalf("the transcript does not name the image:\n%s", text)
	}
	if len(m.attachments) != 0 {
		t.Fatal("the image waits for the next message too")
	}
}

func TestKittyPlaceholdersCoverTheImage(t *testing.T) {
	cols, rows := cellBox(1200, 600)
	if cols != maxImageCols || rows != 12 {
		t.Fatalf("cell box = %dx%d", cols, rows)
	}
	grid := kittyGrid(7, cols, rows)
	lines := strings.Split(grid, "\n")
	if len(lines) != rows || strings.Count(lines[0], string(kittyPlaceholder)) != cols || !strings.Contains(lines[0], "\x1b[38;2;0;0;7m") {
		t.Fatalf("grid = %q", lines[0])
	}
	if seq := kittyTransmit(7, testImage(t), cols, rows); !strings.Contains(seq, "a=t,t=d,i=7") || !strings.Contains(seq, "a=p,U=1,i=7,c=48,r=12") {
		t.Fatalf("transmit = %q", seq[:80])
	}
}

func testImage(t *testing.T) llm.Image {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return llm.Image{MediaType: "image/png", Data: buf.Bytes()}
}

func TestImagesAToolShowedTheModelShowToo(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	img := testImage(t)
	m = step(t, m, eventMsg{ev: core.Event{Type: eventToolImages, Data: core.ToolImagesData{Tool: "browser", Images: []core.ImageData{{MediaType: img.MediaType, Data: img.Base64()}}}}})
	if text := ansi.Strip(m.tr.Render(100)); !strings.Contains(text, "from browser, 2×2 PNG") {
		t.Fatalf("the transcript does not show the tool's image:\n%s", text)
	}
}
