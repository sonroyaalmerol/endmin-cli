package acp

import (
	"bytes"
	"testing"
)

func drainBufferPool() {
	bufferPool.mu.Lock()
	bufferPool.free = nil
	bufferPool.retained = 0
	bufferPool.mu.Unlock()
}

func pooledBytes() (int, int) {
	bufferPool.mu.Lock()
	defer bufferPool.mu.Unlock()
	return bufferPool.retained, len(bufferPool.free)
}

func TestBufferPoolRetainedBytesBounded(t *testing.T) {
	drainBufferPool()
	t.Cleanup(drainBufferPool)
	sizes := []int{1 << 20, 3 << 20, 4 << 20}
	for range 64 {
		for _, size := range sizes {
			releaseBuffer(bytes.NewBuffer(make([]byte, 0, size)))
			retained, count := pooledBytes()
			if retained > maxRetainedBytes {
				t.Fatalf("released %d byte buffer: retained = %d bytes, want <= %d", size, retained, maxRetainedBytes)
			}
			if count > maxPooledBuffers {
				t.Fatalf("released %d byte buffer: pooled buffers = %d, want <= %d", size, count, maxPooledBuffers)
			}
		}
	}
	retained, count := pooledBytes()
	if count == 0 {
		t.Fatal("pool retained nothing after releasing large buffers")
	}
	if retained > maxRetainedBytes {
		t.Fatalf("retained = %d bytes, want <= %d", retained, maxRetainedBytes)
	}
}

func TestBufferPoolSkipsOversizedBuffers(t *testing.T) {
	drainBufferPool()
	t.Cleanup(drainBufferPool)
	releaseBuffer(bytes.NewBuffer(make([]byte, 0, maxPooledBuffer+1)))
	if retained, count := pooledBytes(); retained != 0 || count != 0 {
		t.Fatalf("pool retained oversized buffer: %d bytes in %d buffers", retained, count)
	}
}

func TestBufferPoolGetReleasesRetained(t *testing.T) {
	drainBufferPool()
	t.Cleanup(drainBufferPool)
	releaseBuffer(bytes.NewBuffer(make([]byte, 0, 1<<20)))
	before, _ := pooledBytes()
	buf := getBuffer()
	after, count := pooledBytes()
	if before == 0 || after >= before || count != 0 {
		t.Fatalf("retained before = %d, after = %d, count = %d", before, after, count)
	}
	releaseBuffer(buf)
}
