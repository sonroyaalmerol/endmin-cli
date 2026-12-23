package driver

import (
	"context"
	"errors"
	"sync"
	"time"
)

type pausableAttempt struct {
	context.Context
	cancel    context.CancelCauseFunc
	mu        sync.Mutex
	remaining time.Duration
	started   time.Time
	timer     *time.Timer
	running   bool
	stopped   bool
}

func newPausableAttempt(parent context.Context, timeout time.Duration) *pausableAttempt {
	child, cancel := context.WithCancelCause(parent)
	attempt := &pausableAttempt{
		Context:   child,
		cancel:    cancel,
		remaining: timeout,
		started:   time.Now(),
		running:   true,
	}
	attempt.timer = time.AfterFunc(timeout, attempt.expire)
	return attempt
}

func (a *pausableAttempt) Deadline() (time.Time, bool) {
	own, ok := a.deadline()
	if parentDeadline, parentOK := a.Context.Deadline(); parentOK && (!ok || parentDeadline.Before(own)) {
		return parentDeadline, true
	}
	return own, ok
}

func (a *pausableAttempt) Err() error {
	err := a.Context.Err()
	if err == nil {
		return nil
	}
	if errors.Is(context.Cause(a.Context), context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return err
}

func (a *pausableAttempt) deadline() (time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped {
		return time.Time{}, false
	}
	if a.running {
		return a.started.Add(a.remaining), true
	}
	return time.Now().Add(a.remaining), true
}

func (a *pausableAttempt) expire() {
	a.mu.Lock()
	if a.stopped || !a.running {
		a.mu.Unlock()
		return
	}
	a.running = false
	a.remaining = 0
	a.mu.Unlock()
	a.cancel(context.DeadlineExceeded)
}

func (a *pausableAttempt) pause() func() {
	a.mu.Lock()
	if !a.stopped && a.running {
		a.remaining -= time.Since(a.started)
		if a.remaining < 0 {
			a.remaining = 0
		}
		a.timer.Stop()
		a.running = false
	}
	a.mu.Unlock()
	return a.resume
}

func (a *pausableAttempt) resume() {
	a.mu.Lock()
	if a.stopped || a.running {
		a.mu.Unlock()
		return
	}
	if a.remaining <= 0 {
		a.mu.Unlock()
		a.cancel(context.DeadlineExceeded)
		return
	}
	a.started = time.Now()
	a.running = true
	a.timer.Reset(a.remaining)
	a.mu.Unlock()
}

func (a *pausableAttempt) stop() {
	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return
	}
	a.stopped = true
	a.running = false
	a.timer.Stop()
	a.mu.Unlock()
	a.cancel(context.Canceled)
}

type attemptScope struct {
	base    context.Context
	attempt *pausableAttempt
	outer   *attemptScope
}

func approvalWaitContext(ctx context.Context, scope *attemptScope) (context.Context, func()) {
	if scope == nil {
		return ctx, func() {}
	}
	var pauses []func()
	for current := scope; current != nil; current = current.outer {
		pauses = append(pauses, current.attempt.pause())
	}
	return scope.base, func() {
		for i := len(pauses) - 1; i >= 0; i-- {
			pauses[i]()
		}
	}
}
