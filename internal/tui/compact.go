package tui

import (
	"bytes"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// compactANSI rewrites styled text to look the same in fewer bytes. Glamour
// styles every word and every padding space on its own, so a line of 116
// columns comes out as 2 KB; this joins runs that share a style and drops the
// padding at the end of a line where it cannot be seen. It keeps everything it
// does not understand as it is.
func compactANSI(text string) string {
	out := make([]byte, 0, len(text)/2)
	var open string // the parameters of the style in effect, "" for none
	reset := false  // a reset is due, unless the same style follows at once
	flush := func() {
		if reset {
			out = append(out, "\x1b[m"...)
			reset, open = false, ""
		}
	}
	for i := 0; i < len(text); {
		c := text[i]
		if c == '\x1b' && i+1 < len(text) && text[i+1] == '[' {
			end := i + 2
			for end < len(text) && (text[end] >= '0' && text[end] <= '9' || text[end] == ';') {
				end++
			}
			if end < len(text) && text[end] == 'm' {
				params := text[i+2 : end]
				i = end + 1
				switch {
				case params == "" || params == "0":
					if open != "" {
						reset = true
					}
				case reset && params == open:
					reset = false
				default:
					flush()
					out = append(out, "\x1b["...)
					out = append(out, params...)
					out = append(out, 'm')
					open = params
				}
				continue
			}
		}
		if c == '\n' {
			flush()
			out = trimInvisible(out)
		} else {
			flush()
		}
		out = append(out, c)
		i++
	}
	flush()
	out = trimInvisible(out)
	// The text is kept as long as its block is shown: when the guess at its
	// size was far off, it is copied to its size rather than keep the rest.
	if cap(out) > 2*len(out)+64 {
		return string(out)
	}
	return base.Own(out)
}

// trimInvisible cuts the spaces at the end of the last line of out that look
// like nothing: plain ones, and those under a style that shows nothing on a
// space, such as a foreground color or bold.
func trimInvisible(out []byte) []byte {
	from := lastLine(out)
	for {
		for len(out) > from && out[len(out)-1] == ' ' {
			out = out[:len(out)-1]
		}
		body, styled := bytes.CutSuffix(out[from:], []byte("\x1b[m"))
		if !styled || len(body) == 0 || body[len(body)-1] != ' ' && body[len(body)-1] != 'm' {
			return out
		}
		start := bytes.LastIndex(body, []byte("\x1b["))
		if start < 0 {
			return out
		}
		end := start + bytes.IndexByte(body[start:], 'm')
		if end < start || !invisibleOnSpace(base.View(body[start+2:end])) {
			return out
		}
		text := bytes.TrimRight(body[end+1:], " ")
		if len(text) == len(body)-end-1 && len(text) > 0 {
			return out
		}
		if len(text) > 0 {
			return append(out[:from+end+1+len(text)], "\x1b[m"...)
		}
		out = out[:from+start]
	}
}

func lastLine(out []byte) int {
	return bytes.LastIndexByte(out, '\n') + 1
}

// invisibleOnSpace says whether an SGR style shows nothing on a space: it sets
// only a foreground color, bold, faint or italic.
func invisibleOnSpace(params string) bool {
	var list [8]string
	parts := list[:0]
	for part := range strings.SplitSeq(params, ";") {
		parts = append(parts, part)
	}
	for i := 0; i < len(parts); i++ {
		switch parts[i] {
		case "1", "2", "3", "22", "23", "39":
		case "38":
			if i+1 < len(parts) && parts[i+1] == "5" {
				i += 2
			} else if i+1 < len(parts) && parts[i+1] == "2" {
				i += 4
			} else {
				return false
			}
		default:
			if n := len(parts[i]); n == 2 && parts[i][0] == '3' && parts[i][1] <= '7' || n == 2 && parts[i][0] == '9' {
				continue
			}
			return false
		}
	}
	return true
}

// plainBlock is a block as /export writes it: without styling or the spaces
// that end its lines, at its own size.
func plainBlock(text string) string {
	plain := ansi.Strip(text)
	out := make([]byte, 0, len(plain))
	for rest := plain; ; {
		line, more, found := strings.Cut(rest, "\n")
		out = append(out, strings.TrimRight(line, " ")...)
		if !found {
			return base.Own(out)
		}
		out = append(out, '\n')
		rest = more
	}
}
