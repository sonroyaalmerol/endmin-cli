package daemon

import (
	"bytes"
	"errors"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
)

const (
	// stateEvery is how often an attached run's state is looked at; it is
	// pushed only when it changed.
	stateEvery = 250 * time.Millisecond
	// maxBatch bounds how many events go in one push.
	maxBatch = 512
)

// attachment is a run a connection attached to.
type attachment struct {
	run  *core.Run
	sub  *core.Subscription
	done chan struct{}
	// last and stretch say what the frontend has: every event up to last,
	// and of the text streaming then, stretch.
	last    uint64
	stretch wire.Stretch
	state   []byte
	check   []byte
	once    sync.Once
	// release tells the server the frontend left the run.
	release func()
}

func (a *attachment) stop() {
	a.once.Do(func() {
		close(a.done)
		if a.release != nil {
			a.release()
		}
	})
}

// attach takes the run's history and subscription at once and answers with
// what the frontend misses; follow then pushes the rest.
func (c *conn) attach(params wire.AttachParams) (wire.Attached, error) {
	run, err := c.s.opts.Core.Run(params.RunID)
	if errors.Is(err, core.ErrNotFound) {
		// A saved run starts again for whoever attaches, as a frontend that
		// followed it does after the daemon restarted.
		run, err = c.s.opts.Core.Restore(c.ctx, params.RunID)
	}
	if err != nil {
		return wire.Attached{}, err
	}
	history, sub := run.Attach()
	a := &attachment{run: run, sub: sub, done: make(chan struct{}), last: params.Since, stretch: params.Stretch, release: c.s.hold(run.ID(), c.viewer)}
	events := wire.Missed(history, params.Since, params.Stretch)
	for _, event := range events {
		a.stretch.Add(event)
		a.last = event.Seq
	}
	state, err := a.runState()
	if err != nil {
		a.stop()
		sub.Unsubscribe()
		return wire.Attached{}, err
	}
	c.mu.Lock()
	old := c.runs[run.ID()]
	c.runs[run.ID()] = a
	c.mu.Unlock()
	if old != nil {
		old.stop()
	}
	return wire.Attached{RunID: run.ID(), Events: events, State: state}, nil
}

// runState is the run's state, with its checkpoint when that changed.
func (a *attachment) runState() (wire.RunState, error) {
	out := wire.RunState{State: a.run.State()}
	state, err := wire.Marshal(out.State)
	if err != nil {
		return out, err
	}
	a.state = state
	checkpoint := a.run.Checkpoint()
	check, err := wire.Marshal(checkpoint)
	if err != nil {
		return out, err
	}
	if !bytes.Equal(check, a.check) {
		a.check = check
		out.Checkpoint = &checkpoint
	}
	return out, nil
}

func (c *conn) follow(runID string) {
	c.mu.Lock()
	a := c.runs[runID]
	c.mu.Unlock()
	if a == nil {
		return
	}
	c.wg.Go(func() { c.forward(a) })
}

func (c *conn) detach(runID string) {
	c.mu.Lock()
	a := c.runs[runID]
	delete(c.runs, runID)
	c.mu.Unlock()
	if a != nil {
		a.stop()
	}
}

// forward pushes the run's events as they come and its state when it
// changed. When the link falls behind, the events waiting go in one push and
// streamed text in them is joined; events the subscription had to drop are
// taken again from the run's history.
func (c *conn) forward(a *attachment) {
	ticker := time.NewTicker(stateEvery)
	defer ticker.Stop()
	defer func() { a.sub.Unsubscribe() }()
	for {
		select {
		case event, ok := <-a.sub.Events():
			if !ok {
				c.pushState(a)
				c.mu.Lock()
				if c.runs[a.run.ID()] == a {
					delete(c.runs, a.run.ID())
				}
				c.mu.Unlock()
				a.stop()
				return
			}
			batch := c.drain(a, event)
			if len(batch) == 0 {
				continue
			}
			for _, event := range batch {
				a.stretch.Add(event)
				a.last = event.Seq
			}
			if !c.push(wire.PushEvents, a.run.ID(), batch) {
				return
			}
		case <-ticker.C:
			if !c.pushState(a) {
				return
			}
		case <-a.done:
			return
		case <-c.ctx.Done():
			return
		}
	}
}

// drain takes event and every one already waiting after it.
func (c *conn) drain(a *attachment, first core.Event) []core.Event {
	batch := []core.Event{first}
waiting:
	for len(batch) < maxBatch {
		select {
		case event, ok := <-a.sub.Events():
			if !ok {
				break waiting
			}
			batch = append(batch, event)
		default:
			break waiting
		}
	}
	return c.mend(a, batch)
}

// mend replaces batch from the run's history when events are missing from
// it, and joins its streamed text.
func (c *conn) mend(a *attachment, batch []core.Event) []core.Event {
	next := a.last + 1
	whole := true
	for _, event := range batch {
		if event.Seq != next {
			whole = false
			break
		}
		next++
	}
	if !whole {
		a.sub.Unsubscribe()
		var history []core.Event
		history, a.sub = a.run.Attach()
		batch = wire.Missed(history, a.last, a.stretch)
	}
	return wire.Join(batch)
}

func (c *conn) pushState(a *attachment) bool {
	state, err := wire.Marshal(a.run.State())
	if err != nil {
		return true
	}
	checkpoint := a.run.Checkpoint()
	check, err := wire.Marshal(checkpoint)
	if err != nil {
		return true
	}
	stateChanged := !bytes.Equal(state, a.state)
	checkChanged := !bytes.Equal(check, a.check)
	if !stateChanged && !checkChanged {
		return true
	}
	a.state, a.check = state, check
	out := struct {
		State      wire.Raw `json:"state"`
		Checkpoint wire.Raw `json:"checkpoint,omitempty"`
	}{State: state}
	if checkChanged {
		out.Checkpoint = check
	}
	return c.push(wire.PushRun, a.run.ID(), out)
}
