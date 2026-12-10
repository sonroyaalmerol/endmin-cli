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

func (b *byteBudget) Write(text string) bool {
	if b.reason == "bytes" {
		return false
	}
	remaining := b.limit - len(b.buffer)
	if remaining <= 0 {
		b.reason = "bytes"
		return false
	}
	if len(text) <= remaining {
		b.buffer = append(b.buffer, text...)
		return true
	}
	b.buffer = append(b.buffer, text[:remaining]...)
	b.reason = "bytes"
	return false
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
