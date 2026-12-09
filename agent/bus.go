package agent

import (
	"sync"
	"sync/atomic"
)

const DefaultBuffer = 256

type Bus struct {
	mu     sync.Mutex
	subs   map[*Subscription]struct{}
	buffer int
	closed bool
}

type Subscription struct {
	bus     *Bus
	ch      chan Event
	dropped atomic.Int64
	closed  atomic.Bool
}

func NewBus(buffer int) *Bus {
	if buffer <= 0 {
		buffer = DefaultBuffer
	}
	return &Bus{subs: make(map[*Subscription]struct{}), buffer: buffer}
}

func (b *Bus) Subscribe() *Subscription {
	b.mu.Lock()
	defer b.mu.Unlock()
	sub := &Subscription{bus: b, ch: make(chan Event, b.buffer)}
	if b.closed {
		sub.closed.Store(true)
		close(sub.ch)
		return sub
	}
	b.subs[sub] = struct{}{}
	return sub
}

func (b *Bus) Publish(ev Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	for sub := range b.subs {
		select {
		case sub.ch <- ev:
		default:
			sub.dropped.Add(1)
		}
	}
}

func (b *Bus) Close() {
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
	b.subs = make(map[*Subscription]struct{})
}

func (s *Subscription) Events() <-chan Event {
	return s.ch
}

func (s *Subscription) Dropped() int64 {
	return s.dropped.Load()
}

func (s *Subscription) Unsubscribe() {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	if s.closed.Load() {
		return
	}
	s.closed.Store(true)
	delete(s.bus.subs, s)
	close(s.ch)
}
