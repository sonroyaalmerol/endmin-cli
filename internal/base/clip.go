package base

import (
	"strings"
	"unicode"
	"unicode/utf8"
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

// Head is at most max bytes of text, cut back to a rune start; a max below 1
// keeps nothing.
func Head(text string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(text) <= max {
		return text
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

// ClipBytes is at most max bytes of text followed by an ellipsis when it cuts.
func ClipBytes(text string, max int) string {
	if len(text) <= max {
		return text
	}
	return Head(text, max) + "…"
}

// ClipRunes is at most max runes of text, cut to whole runes, with an ellipsis
// when it cuts. A max below 1 keeps nothing.
func ClipRunes(text string, max int) string {
	if max < 1 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max-1]) + "…"
}

// FirstLine is text before its first newline.
func FirstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

// OneLine is text with all runs of white space, newlines included, as one
// space.
func OneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// Plural is "s" for any count but one.
func Plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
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
