package base

import (
	"fmt"
	"strings"
)

// TextBuffer collects text piece by piece. Unlike strings.Builder its
// methods return nothing, so there is no error result to discard.
type TextBuffer struct{ parts []string }

// Add appends text as it is.
func (b *TextBuffer) Add(text ...string) { b.parts = append(b.parts, text...) }

// Addf appends formatted text.
func (b *TextBuffer) Addf(format string, args ...any) {
	b.parts = append(b.parts, fmt.Sprintf(format, args...))
}

// String is everything added, in order.
func (b *TextBuffer) String() string { return strings.Join(b.parts, "") }
