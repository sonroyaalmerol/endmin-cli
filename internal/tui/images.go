package tui

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"strings"
	"sync/atomic"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

// In a terminal that speaks the kitty graphics protocol with Unicode
// placeholders, kitty and Ghostty, the transcript shows images themselves;
// elsewhere a line that names them.

const (
	maxImageCols     = 48
	maxImageRows     = 16 // the rows rowDiacritics can mark
	kittyChunk       = 4096
	kittyPlaceholder = '\U0010EEEE'
)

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
