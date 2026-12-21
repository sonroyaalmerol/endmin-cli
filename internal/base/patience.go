package base

import (
	"context"
	"sync"
	"time"
)

type patienceKey struct{}

// patience is a timeout that a wait for a person does not use up. It has a
// Done channel of its own, so that contexts made from it end with its error.
type patience struct {
	context.Context
	done chan struct{}

	mu    sync.Mutex
	err   error
	timer *time.Timer
	left  time.Duration // as of since
	since time.Time
	waits int
}

// WithPatience is context.WithTimeout for work that may have to ask a person:
// its time stands still between Waiting and the end of that wait.
func WithPatience(parent context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	p := &patience{Context: parent, done: make(chan struct{}), left: limit, since: time.Now()}
	p.mu.Lock()
	p.timer = time.AfterFunc(limit, p.expire)
	p.mu.Unlock()
	unlink := context.AfterFunc(parent, func() { p.end(parent.Err()) })
	return p, func() {
		unlink()
		p.end(context.Canceled)
	}
}

// Waiting stops the time of every WithPatience that ctx comes from until
// resume is called. Waits may overlap.
func Waiting(ctx context.Context) (resume func()) {
	var stopped []*patience
	for p := patienceOf(ctx); p != nil; p = patienceOf(p.Context) {
		p.pause()
		stopped = append(stopped, p)
	}
	return sync.OnceFunc(func() {
		for _, p := range stopped {
			p.resume()
		}
	})
}

// TimeLeft is what remains of the nearest WithPatience; ok is false without
// one.
func TimeLeft(ctx context.Context) (left time.Duration, ok bool) {
	p := patienceOf(ctx)
	if p == nil {
		return 0, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.remaining(), true
}

func patienceOf(ctx context.Context) *patience {
	p, _ := ctx.Value(patienceKey{}).(*patience)
	return p
}

func (p *patience) Value(key any) any {
	if key == (patienceKey{}) {
		return p
	}
	return p.Context.Value(key)
}

func (p *patience) Done() <-chan struct{} { return p.done }

func (p *patience) Err() error {
	if err := p.Context.Err(); err != nil {
		p.end(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

func (p *patience) end(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.endLocked(err)
}

func (p *patience) endLocked(err error) {
	if p.err != nil {
		return
	}
	p.err = err
	p.timer.Stop()
	close(p.done)
}

// expire ends the time unless a wait began, or ended with time left, while
// the timer was going off.
func (p *patience) expire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.waits == 0 && p.remaining() <= 0 {
		p.endLocked(context.DeadlineExceeded)
	}
}

func (p *patience) remaining() time.Duration {
	if p.waits > 0 {
		return p.left
	}
	return p.left - time.Since(p.since)
}

func (p *patience) pause() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.waits == 0 {
		p.left = p.remaining()
		p.timer.Stop()
	}
	p.waits++
}

func (p *patience) resume() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.waits--
	if p.waits == 0 && p.err == nil {
		p.since = time.Now()
		p.timer.Reset(p.left)
	}
}
