// Package output collects numbered lines of tool output up to a byte limit.
package output

import "strconv"

type ByteBudget struct {
	limit  int
	buffer []byte
	reason string
}

func NewByteBudget(limit, hint int) *ByteBudget {
	return &ByteBudget{limit: limit, buffer: make([]byte, 0, hint)}
}

// Bytes is the output written so far.
func (b *ByteBudget) Bytes() []byte {
	return b.buffer
}

// WriteLine appends line n, with an unpadded line number, and reports whether it
// fit; see Write.
func (b *ByteBudget) WriteLine(n int, text []byte) bool {
	if b.reason != "" {
		return false
	}
	digits := 1
	for v := n; v >= 10; v /= 10 {
		digits++
	}
	need := digits + 1 + len(text) + 1
	if remaining := b.limit - len(b.buffer); remaining <= 0 || need > remaining {
		b.SetReason("bytes")
		return false
	}
	b.buffer = strconv.AppendInt(b.buffer, int64(n), 10)
	b.buffer = append(b.buffer, '\t')
	b.buffer = append(b.buffer, text...)
	b.buffer = append(b.buffer, '\n')
	return true
}

func (b *ByteBudget) Len() int {
	return len(b.buffer)
}

func (b *ByteBudget) Reason() string {
	return b.reason
}

func (b *ByteBudget) SetReason(reason string) {
	if b.reason == "" {
		b.reason = reason
	}
}
