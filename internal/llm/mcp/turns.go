package mcp

import (
	"context"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// maxParallelCalls is how many calls that may overlap run at once.
const maxParallelCalls = 8

// turns lets tool calls start in the order they arrived: a call that may not
// overlap waits for those before it and holds back those after it. The SDK
// hands calls over all at once, in any order.
type turns struct {
	mu      sync.Mutex
	open    map[jsonrpc.ID]*turn
	queue   []*turn
	running int
	alone   bool // the running call may not overlap

	ending  bool
	settled chan struct{}
	once    sync.Once
}

type turn struct {
	arrived, parallel, running bool

	ready chan struct{}
}

func newTurns() *turns {
	return &turns{open: map[jsonrpc.ID]*turn{}, settled: make(chan struct{})}
}

// expect notes a request that is owed an answer; one that is a tool call gets
// the next turn.
func (t *turns) expect(id jsonrpc.ID, toolCall bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.open[id] != nil {
		return
	}
	next := &turn{ready: make(chan struct{})}
	t.open[id] = next
	if toolCall {
		t.queue = append(t.queue, next)
	}
}

// wait returns once the call may run, or with why it may not.
func (t *turns) wait(ctx context.Context, id jsonrpc.ID, parallel bool) error {
	t.mu.Lock()
	own := t.open[id]
	if own == nil {
		t.mu.Unlock()
		return ErrConnClosed
	}
	own.arrived, own.parallel = true, parallel
	t.advance()
	t.mu.Unlock()
	select {
	case <-own.ready:
	case <-ctx.Done():
	}
	return ctx.Err()
}

// answered ends the turn of a request.
func (t *turns) answered(id jsonrpc.ID) {
	t.mu.Lock()
	defer t.mu.Unlock()
	own := t.open[id]
	if own == nil {
		return
	}
	delete(t.open, id)
	if own.running {
		t.running--
		t.alone = false
	} else {
		for i, queued := range t.queue {
			if queued == own {
				t.queue = append(t.queue[:i], t.queue[i+1:]...)
				break
			}
		}
	}
	t.advance()
	t.settle()
}

func (t *turns) advance() {
	for len(t.queue) > 0 && !t.alone && t.running < maxParallelCalls {
		next := t.queue[0]
		if !next.arrived || !next.parallel && t.running > 0 {
			return
		}
		t.queue[0] = nil
		t.queue = t.queue[1:]
		t.running++
		t.alone = !next.parallel
		next.running = true
		close(next.ready)
	}
}

// end is closed once every request so far has its answer.
func (t *turns) end() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ending = true
	t.settle()
	return t.settled
}

func (t *turns) settle() {
	if t.ending && len(t.open) == 0 {
		t.once.Do(func() { close(t.settled) })
	}
}
