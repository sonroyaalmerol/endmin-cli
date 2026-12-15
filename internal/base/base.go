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
}

func NewBus[T any](buffer int) *Bus[T] {
	if buffer <= 0 {
		buffer = DefaultBusBuffer
	}
	return &Bus[T]{subs: make(map[*Subscription[T]]struct{}), buffer: buffer}
}

func (b *Bus[T]) Subscribe() *Subscription[T] {
	b.mu.Lock()
	defer b.mu.Unlock()
	sub := &Subscription[T]{bus: b, ch: make(chan T, b.buffer)}
	if b.closed {
		sub.closed.Store(true)
		close(sub.ch)
		return sub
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
		select {
		case sub.ch <- value:
		default:
			sub.dropped.Add(1)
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
	defer s.bus.mu.Unlock()
	if s.closed.Load() {
		return
	}
	s.closed.Store(true)
	delete(s.bus.subs, s)
	close(s.ch)
}
