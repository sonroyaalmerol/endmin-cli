package toolkit

import (
	"fmt"
	"strings"
)

// Buffer collects text for a tool result. Unlike strings.Builder its
// methods return nothing, so there is no error result to discard.
type Buffer struct{ parts []string }

// Add appends text as it is.
func (b *Buffer) Add(text ...string) { b.parts = append(b.parts, text...) }

// Addf appends formatted text.
func (b *Buffer) Addf(format string, args ...any) {
	b.parts = append(b.parts, fmt.Sprintf(format, args...))
}

// String is everything added, in order.
func (b *Buffer) String() string { return strings.Join(b.parts, "") }
