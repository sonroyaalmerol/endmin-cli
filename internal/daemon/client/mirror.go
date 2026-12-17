package client

import (
	"context"
	"slices"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/setup"
)

// mirror is the copy of a topic the daemon keeps current.
type mirror struct {
	params wire.TopicParams
	decode func(wire.Raw) (any, error)

	mu    sync.Mutex
	value any
	// moved is told of every new value.
	moved chan struct{}
	// edits are changes the frontend made, laid over the daemon's value
	// until a value pushed after the daemon took them has them already.
	edits []*edit
}

type edit struct {
	change func(any) any
	taken  bool
}

func mirrorKey(topic, key string) string { return topic + "\x00" + key }

func (m *mirror) set(raw wire.Raw) {
	value, err := m.decode(raw)
	if err != nil {
		return
	}
	m.mu.Lock()
	m.value = value
	kept := m.edits[:0]
	for _, e := range m.edits {
		if !e.taken {
			kept = append(kept, e)
		}
	}
	m.edits = kept
	m.mu.Unlock()
	if m.moved != nil {
		select {
		case m.moved <- struct{}{}:
		default:
		}
	}
}

func (m *mirror) get() any {
	m.mu.Lock()
	defer m.mu.Unlock()
	value := m.value
	for _, e := range m.edits {
		value = e.change(value)
	}
	return value
}

// edit lays change over the value at once. answered tells it how the
// daemon took the change: a refused change goes at once, a taken one with
// the next value the daemon pushes.
func (m *mirror) edit(change func(any) any) (answered func(err error)) {
	e := &edit{change: change}
	m.mu.Lock()
	m.edits = append(m.edits, e)
	m.mu.Unlock()
	return func(err error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if err == nil {
			e.taken = true
			return
		}
		m.edits = slices.DeleteFunc(m.edits, func(x *edit) bool { return x == e })
	}
}

func decodeAs[T any](raw wire.Raw) (any, error) {
	var value T
	err := wire.Unmarshal(raw, &value)
	return value, err
}

// Watch subscribes to topic, waiting for its first value only the first
// time; from then on the daemon keeps it current.
func (c *Client) Watch(ctx context.Context, topic, key string) error {
	_, err := c.watch(ctx, wire.TopicParams{Topic: topic, Key: key})
	return err
}

func (c *Client) watch(ctx context.Context, params wire.TopicParams) (*mirror, error) {
	id := mirrorKey(params.Topic, params.Key)
	c.mu.Lock()
	m := c.mirrors[id]
	if m != nil {
		c.mu.Unlock()
		return m, nil
	}
	m = &mirror{params: params, decode: decoderFor(params.Topic)}
	if params.Topic == wire.TopicSetup {
		m.moved = c.setupMoved
	}
	c.mirrors[id] = m
	c.mu.Unlock()
	if err := c.subscribe(ctx, m); err != nil {
		c.mu.Lock()
		delete(c.mirrors, id)
		c.mu.Unlock()
		return nil, err
	}
	return m, nil
}

// subscribe sets the first value as the answer is read, so a value the
// daemon pushes after it is never overwritten by it.
func (c *Client) subscribe(ctx context.Context, m *mirror) error {
	done := make(chan error, 1)
	id, err := c.send(ctx, wire.Subscribe, m.params, func(f wire.Frame) {
		var raw wire.Raw
		err := result(f, &raw)
		if err == nil {
			m.set(raw)
		}
		select {
		case done <- err:
		default:
		}
	})
	if err != nil {
		return err
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		c.Go(wire.Cancel, wire.CancelParams{ID: id}, func(error) {})
		return ctx.Err()
	}
}

func decoderFor(topic string) func(wire.Raw) (any, error) {
	switch topic {
	case wire.TopicRuns:
		return decodeAs[[]core.State]
	case wire.TopicConfig:
		return decodeAs[wire.Config]
	case wire.TopicSessions:
		return decodeAs[wire.Sessions]
	case wire.TopicSetup:
		return decodeAs[setup.Status]
	}
	return decodeAs[wire.Workspace]
}

// held is the topic's value as the frontend has it, or the zero value while
// it does not watch the topic.
func held[T any](c *Client, topic, key string) T {
	c.mu.Lock()
	m := c.mirrors[mirrorKey(topic, key)]
	c.mu.Unlock()
	var zero T
	if m == nil {
		return zero
	}
	value, ok := m.get().(T)
	if !ok {
		return zero
	}
	return value
}

// Runs are every run of the daemon.
func (c *Client) Runs() []core.State { return held[[]core.State](c, wire.TopicRuns, "") }

// Config is the daemon's settings.
func (c *Client) Config() wire.Config { return held[wire.Config](c, wire.TopicConfig, "") }

// Workspace is what the daemon knows of the folder cwd.
func (c *Client) Workspace(cwd string) wire.Workspace {
	return held[wire.Workspace](c, wire.TopicWorkspace, cwd)
}

// Sessions are the saved sessions of every folder.
func (c *Client) Sessions() wire.Sessions { return held[wire.Sessions](c, wire.TopicSessions, "") }
