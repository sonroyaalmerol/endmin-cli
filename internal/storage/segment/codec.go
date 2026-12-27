package segment

import (
	"slices"
	"sync"

	"github.com/klauspost/compress/zstd"
)

const (
	encoderWindowBytes = 1 << 20
	decoderWindowBytes = 4 << 20
	maxPooledBytes     = 1 << 20
)

var encoders, decoders, bufferPool sync.Pool

func takeEncoder() (*zstd.Encoder, error) {
	if encoder, ok := encoders.Get().(*zstd.Encoder); ok {
		return encoder, nil
	}
	return zstd.NewWriter(nil,
		zstd.WithEncoderConcurrency(1),
		zstd.WithWindowSize(encoderWindowBytes),
		zstd.WithLowerEncoderMem(true))
}

func takeDecoder() (*zstd.Decoder, error) {
	if decoder, ok := decoders.Get().(*zstd.Decoder); ok {
		return decoder, nil
	}
	return zstd.NewReader(nil,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxWindow(decoderWindowBytes),
		zstd.WithDecoderMaxMemory(MaxPayloadBytes))
}

type buffers struct {
	frame []byte
	raw   []byte
}

func takeBuffers() *buffers {
	if pooled, ok := bufferPool.Get().(*buffers); ok {
		return pooled
	}
	return &buffers{}
}

func (b *buffers) release() {
	if cap(b.frame) > maxPooledBytes {
		b.frame = nil
	}
	if cap(b.raw) > maxPooledBytes {
		b.raw = nil
	}
	bufferPool.Put(b)
}

func resize(buffer []byte, size int) []byte {
	return slices.Grow(buffer[:0], size)[:size]
}
