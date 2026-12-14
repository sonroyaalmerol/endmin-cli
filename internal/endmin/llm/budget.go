package llm

import "bytes"

type byteBudget struct {
	limit  int
	buffer []byte
	reason string
}

func newByteBudget(limit int) *byteBudget {
	return &byteBudget{limit: limit}
}

// Write appends one whole line and reports whether it fit. A line that does not
// fit is not written at all: a half-written line reads as if the file ended
// mid-line, which misleads the model more than a clean cut does.
func (b *byteBudget) Write(text string) bool {
	if b.reason != "" {
		return false
	}
	remaining := b.limit - len(b.buffer)
	if remaining <= 0 || len(text) > remaining {
		b.SetReason("bytes")
		return false
	}
	b.buffer = append(b.buffer, text...)
	return true
}

func (b *byteBudget) String() string {
	return string(b.buffer)
}

func (b *byteBudget) Len() int {
	return len(b.buffer)
}

func (b *byteBudget) Reason() string {
	return b.reason
}

func (b *byteBudget) SetReason(reason string) {
	if b.reason == "" {
		b.reason = reason
	}
}

func isBinary(data []byte) bool {
	if len(data) > 8<<10 {
		data = data[:8<<10]
	}
	return bytes.IndexByte(data, 0) >= 0
}
