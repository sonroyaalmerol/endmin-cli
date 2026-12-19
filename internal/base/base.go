// Package base holds the low-level primitives shared across endmin-cli:
// atomic files, file locks, path guards, ignore rules, IDs, error helpers, the
// pub/sub bus, scratch directories, the network guard and the workflow
// database.
package base

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime/debug"
	"sync"
	"sync/atomic"
)

func IgnoreClosed(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrClosed) || errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

func JoinErr(errp *error, fn func() error) {
	*errp = errors.Join(*errp, fn())
}

func Recover(report func(error)) {
	r := recover()
	if r == nil {
		return
	}
	if report == nil {
		return
	}
	report(fmt.Errorf("panic: %v\n%s", r, debug.Stack()))
}

func RandomHex(nbytes int) (string, error) {
	raw := make([]byte, nbytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

const DefaultBusBuffer = 256

type Bus[T any] struct {
	mu     sync.Mutex
	subs   map[*Subscription[T]]struct{}
	buffer int
	closed bool
}

type Subscription[T any] struct {
	bus     *Bus[T]
	ch      chan T
	dropped atomic.Int64
	closed  atomic.Bool
	// Only consumers that guarantee Unsubscribe opt in to ordered overflow.
	stop     chan struct{}
	pending  []T
	draining bool
	wg       sync.WaitGroup
}

func NewBus[T any](buffer int) *Bus[T] {
	if buffer <= 0 {
		buffer = DefaultBusBuffer
	}
	return &Bus[T]{subs: make(map[*Subscription[T]]struct{}), buffer: buffer}
}

func (b *Bus[T]) Subscribe() *Subscription[T] { return b.subscribe(false) }

// SubscribeStream preserves bursts when a rendering or forwarding loop
// falls behind. The consumer must read until close or call Unsubscribe.
func (b *Bus[T]) SubscribeStream() *Subscription[T] { return b.subscribe(true) }

func (b *Bus[T]) subscribe(stream bool) *Subscription[T] {
	b.mu.Lock()
	defer b.mu.Unlock()
	sub := &Subscription[T]{bus: b, ch: make(chan T, b.buffer)}
	if b.closed {
		sub.closed.Store(true)
		close(sub.ch)
		return sub
	}
	if stream {
		sub.stop = make(chan struct{})
	}
	b.subs[sub] = struct{}{}
	return sub
}

func (b *Bus[T]) Publish(value T) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	for sub := range b.subs {
		if sub.draining {
			sub.pending = append(sub.pending, value)
			continue
		}
		select {
		case sub.ch <- value:
		default:
			if sub.stop == nil {
				sub.dropped.Add(1)
				continue
			}
			sub.pending = append(sub.pending, value)
			sub.draining = true
			sub.wg.Go(sub.drain)
		}
	}
}

// The drainer is the only sender until it hands the channel back under
// the bus lock. Never wait on a consumer with the lock held.
func (s *Subscription[T]) drain() {
	for {
		s.bus.mu.Lock()
		if len(s.pending) == 0 {
			s.draining = false
			s.pending = nil
			if s.closed.Load() {
				close(s.ch)
			}
			s.bus.mu.Unlock()
			return
		}
		stop := s.stop
		value := s.pending[0]
		var zero T
		s.pending[0] = zero
		s.pending = s.pending[1:]
		s.bus.mu.Unlock()
		select {
		case s.ch <- value:
		case <-stop:
			close(s.ch)
			return
		}
	}
}

func (b *Bus[T]) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for sub := range b.subs {
		sub.closed.Store(true)
		if sub.draining {
			if sub.stop != nil {
				close(sub.stop)
				sub.stop = nil
			}
			sub.pending = nil
			continue
		}
		close(sub.ch)
	}
	b.subs = make(map[*Subscription[T]]struct{})
}

func (s *Subscription[T]) Events() <-chan T {
	return s.ch
}

func (s *Subscription[T]) Dropped() int64 {
	return s.dropped.Load()
}

func (s *Subscription[T]) Unsubscribe() {
	s.bus.mu.Lock()
	if !s.closed.Swap(true) {
		delete(s.bus.subs, s)
		if !s.draining {
			close(s.ch)
		}
	}
	if s.stop != nil {
		close(s.stop)
		s.stop = nil
		s.pending = nil
	}
	s.bus.mu.Unlock()
	s.wg.Wait()
}
