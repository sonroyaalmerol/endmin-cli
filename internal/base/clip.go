package base

import (
	"unicode"
)

// Clip is text on one line, with runs of white space as one space, cut to at
// most size characters; a size below 1 does not cut.
func Clip(text string, size int) string {
	flat := collapseWhitespace(text)
	if size < 1 {
		return flat
	}
	runes := []rune(flat)
	if len(runes) <= size {
		return flat
	}
	return string(runes[:size-1]) + "…"
}

func collapseWhitespace(text string) string {
	var out []rune
	space := false
	for _, r := range text {
		if isSpace(r) {
			space = len(out) > 0
			continue
		}
		if space {
			out = append(out, ' ')
			space = false
		}
		out = append(out, r)
	}
	return string(out)
}

func isSpace(r rune) bool {
	return unicode.IsSpace(r) || r == '\ufeff'
}
