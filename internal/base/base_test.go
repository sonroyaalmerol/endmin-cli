package base_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

func TestIgnoreClosed(t *testing.T) {
	unrelated := errors.New("unrelated")
	tests := []struct {
		name    string
		in      error
		wantNil bool
	}{
		{name: "nil", in: nil, wantNil: true},
		{name: "os.ErrClosed", in: os.ErrClosed, wantNil: true},
		{name: "wrapped os.ErrClosed", in: fmt.Errorf("close: %w", os.ErrClosed), wantNil: true},
		{name: "net.ErrClosed", in: net.ErrClosed, wantNil: true},
		{name: "wrapped net.ErrClosed", in: fmt.Errorf("close: %w", net.ErrClosed), wantNil: true},
		{name: "io.ErrClosedPipe", in: io.ErrClosedPipe, wantNil: true},
		{name: "wrapped io.ErrClosedPipe", in: fmt.Errorf("close: %w", io.ErrClosedPipe), wantNil: true},
		{name: "os.ErrProcessDone", in: os.ErrProcessDone, wantNil: true},
		{name: "wrapped os.ErrProcessDone", in: fmt.Errorf("signal: %w", os.ErrProcessDone), wantNil: true},
		{name: "unrelated", in: unrelated},
		{name: "wrapped unrelated", in: fmt.Errorf("do: %w", unrelated)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := base.IgnoreClosed(tt.in)
			if tt.wantNil {
				if got != nil {
					t.Fatalf("IgnoreClosed(%v) = %v, want nil", tt.in, got)
				}
				return
			}
			if !errors.Is(got, tt.in) {
				t.Fatalf("IgnoreClosed(%v) = %v, want the same error", tt.in, got)
			}
		})
	}
}

func TestRecover(t *testing.T) {
	var caught error
	func() {
		defer base.Recover(func(err error) { caught = err })
		panic("boom")
	}()
	if caught == nil {
		t.Fatal("Recover did not report the panic")
	}
	if !strings.Contains(caught.Error(), "boom") {
		t.Fatalf("reported error = %v", caught)
	}
	if !strings.Contains(caught.Error(), "goroutine") {
		t.Fatalf("reported error is missing the stack: %v", caught)
	}
	called := false
	func() {
		defer base.Recover(func(error) { called = true })
	}()
	if called {
		t.Fatal("Recover reported a nil panic")
	}
	func() {
		defer base.Recover(nil)
		panic("no reporter")
	}()
}

func TestBufferPoolResetsReusedBuffer(t *testing.T) {
	base.Buffers.Drain()
	t.Cleanup(base.Buffers.Drain)
	seeded := bytes.NewBufferString("pending")
	seeded.Grow(1 << 10)
	pooledCap := seeded.Cap()
	base.Buffers.Put(seeded)
	reused := base.Buffers.Get()
	if reused.Len() != 0 {
		t.Fatalf("Get returned buffer with len %d, want 0", reused.Len())
	}
	if reused.Cap() != pooledCap {
		t.Fatalf("Get returned capacity %d, want pooled capacity %d", reused.Cap(), pooledCap)
	}
}

func TestBufferPoolRetainedBytesBounded(t *testing.T) {
	base.Buffers.Drain()
	t.Cleanup(base.Buffers.Drain)
	sizes := []int{1 << 20, 3 << 20, 4 << 20}
	for range 64 {
		for _, size := range sizes {
			base.Buffers.Put(bytes.NewBuffer(make([]byte, 0, size)))
			retained, count := base.Buffers.Stats()
			if retained > base.MaxRetainedBytes {
				t.Fatalf("released %d byte buffer: retained = %d bytes, want <= %d", size, retained, base.MaxRetainedBytes)
			}
			if count > base.MaxPooledBuffers {
				t.Fatalf("released %d byte buffer: pooled buffers = %d, want <= %d", size, count, base.MaxPooledBuffers)
			}
		}
	}
	retained, count := base.Buffers.Stats()
	if count == 0 {
		t.Fatal("pool retained nothing after releasing large buffers")
	}
	if retained > base.MaxRetainedBytes {
		t.Fatalf("retained = %d bytes, want <= %d", retained, base.MaxRetainedBytes)
	}
}

func TestBufferPoolSkipsOversizedBuffers(t *testing.T) {
	base.Buffers.Drain()
	t.Cleanup(base.Buffers.Drain)
	base.Buffers.Put(bytes.NewBuffer(make([]byte, 0, base.MaxPooledBuffer+1)))
	if retained, count := base.Buffers.Stats(); retained != 0 || count != 0 {
		t.Fatalf("pool retained oversized buffer: %d bytes in %d buffers", retained, count)
	}
}
