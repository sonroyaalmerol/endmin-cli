package base

import (
	"bytes"
	"sync"
)

const (
	MaxPooledBuffer  = 4 << 20
	MaxPooledBuffers = 16
	MaxRetainedBytes = 8 << 20
)

type BufferPool struct {
	mu       sync.Mutex
	free     []*bytes.Buffer
	retained int
}

var Buffers BufferPool

func (p *BufferPool) Get() *bytes.Buffer {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.free)
	if n == 0 {
		return new(bytes.Buffer)
	}
	buf := p.free[n-1]
	p.free[n-1] = nil
	p.free = p.free[:n-1]
	p.retained -= buf.Cap()
	return buf
}

func (p *BufferPool) Put(buf *bytes.Buffer) {
	if buf == nil || buf.Cap() > MaxPooledBuffer {
		return
	}
	buf.Reset()
	p.mu.Lock()
	if len(p.free) < MaxPooledBuffers && p.retained+buf.Cap() <= MaxRetainedBytes {
		p.free = append(p.free, buf)
		p.retained += buf.Cap()
	}
	p.mu.Unlock()
}

func (p *BufferPool) Stats() (retainedBytes, buffers int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.retained, len(p.free)
}

func (p *BufferPool) Drain() {
	p.mu.Lock()
	p.free = nil
	p.retained = 0
	p.mu.Unlock()
}
