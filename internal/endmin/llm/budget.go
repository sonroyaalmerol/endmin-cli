package llm

import (
	"bytes"
	"strings"
)

type byteBudget struct {
	limit   int
	builder strings.Builder
	reason  string
}

func newByteBudget(limit int) *byteBudget {
	return &byteBudget{limit: limit}
}

func (b *byteBudget) Write(text string) bool {
	if b.reason == "bytes" {
		return false
	}
	remaining := b.limit - b.builder.Len()
	if remaining <= 0 {
		b.reason = "bytes"
		return false
	}
	if len(text) <= remaining {
		b.builder.WriteString(text)
		return true
	}
	b.builder.WriteString(text[:remaining])
	b.reason = "bytes"
	return false
}

func (b *byteBudget) String() string {
	return b.builder.String()
}

func (b *byteBudget) Len() int {
	return b.builder.Len()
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
