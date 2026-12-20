package tui

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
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
func kittyTransmit(id uint32, img picture, cols, rows int) string {
	imageBytes := img.Data
	if img.MediaType != "image/png" {
		if decoded, _, err := image.Decode(bytes.NewReader(img.Data)); err == nil {
			var buf bytes.Buffer
			if err := png.Encode(&buf, decoded); err == nil {
				imageBytes = buf.Bytes()
			}
		}
	}
	payload := base64.StdEncoding.EncodeToString(imageBytes)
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

// imageSet are the images the terminal was sent.
type imageSet struct {
	ids  map[string]uint32
	next []tea.Cmd
}

// rows are the cells that show an image, which is sent the first time.
func (s *imageSet) Rows(name, mediaType string, data []byte) []string {
	img := picture{MediaType: mediaType, Data: data}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(img.Data))
	if err != nil || cfg.Width == 0 || cfg.Height == 0 {
		return nil
	}
	cols, rows := cellBox(cfg.Width, cfg.Height)
	id, ok := s.ids[name]
	if !ok {
		id = kittyIDs.Add(1)%0xFFFFFE + 1
		if s.ids == nil {
			s.ids = map[string]uint32{}
		}
		s.ids[name] = id
		s.next = append(s.next, tea.Raw(kittyTransmit(id, img, cols, rows)))
	}
	return strings.Split(kittyGrid(id, cols, rows), "\n")
}

// take is what the terminal is to be sent for the images drawn since.
func (s *imageSet) take() []tea.Cmd {
	out := s.next
	s.next = nil
	return out
}

// picture is an image as it is in its file; the daemon makes it ready for
// the models.
type picture struct {
	MediaType string
	Data      []byte
}

var errNotPicture = errors.New("not a PNG, JPEG, GIF or WebP image")

func newPicture(data []byte) (picture, error) {
	switch kind := http.DetectContentType(data); kind {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return picture{MediaType: kind, Data: data}, nil
	}
	return picture{}, errNotPicture
}

func isPicture(path string) bool {
	return slices.Contains([]string{".png", ".jpg", ".jpeg", ".gif", ".webp"}, strings.ToLower(filepath.Ext(path)))
}

func readPicture(path string) (picture, error) {
	info, err := os.Stat(path)
	if err != nil {
		return picture{}, err
	}
	if info.Size() > maxUpload {
		return picture{}, fmt.Errorf("%s is too large", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return picture{}, err
	}
	return newPicture(data)
}
