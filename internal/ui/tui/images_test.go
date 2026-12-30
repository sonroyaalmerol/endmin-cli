package tui

import (
	"bytes"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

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

func testImage(t *testing.T) picture {
	t.Helper()
	var buf bytes.Buffer
	must.OK(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	return picture{MediaType: "image/png", Data: buf.Bytes()}
}
