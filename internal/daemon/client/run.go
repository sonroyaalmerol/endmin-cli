package client

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
)

// Run is a run of the daemon this frontend attached to. Its state and
// checkpoint are what the daemon pushed last; asking for them never waits.
type Run struct {
	c  *Client
	id string

	mu         sync.Mutex
	state      core.State
	checkpoint core.Checkpoint
	// last and stretch are what the frontend has of the run's events, to
	// attach again from after the link dropped.
	last    uint64
	stretch wire.Stretch
	// backlog holds the events that came before anyone subscribed.
	backlog    []core.Event
	subscribed bool
	streams    []*Stream
	ended      bool
}

// attached is a wire.Attached as a frontend reads it.
type attached struct {
	RunID  string        `json:"runId"`
	Events []wire.Event  `json:"events"`
	State  wire.RunState `json:"state"`
}

// Attach attaches to a run the daemon has, from its start.
func (c *Client) Attach(ctx context.Context, runID string) (*Run, error) {
	if r := c.run(runID); r != nil {
		return r, nil
	}
	return c.attachCall(ctx, wire.RunAttach, wire.AttachParams{RunID: runID}, c.adopt)
}

// Restore starts a saved run again in the daemon and attaches to it.
func (c *Client) Restore(ctx context.Context, runID string) (*Run, error) {
	if r := c.run(runID); r != nil {
		return r, nil
	}
	return c.attachCall(ctx, wire.RunRestore, wire.RunID{RunID: runID}, c.adopt)
}

// Forget removes a saved run that is not going on.
func (c *Client) Forget(ctx context.Context, runID string) error {
	return c.Call(ctx, wire.RunForget, wire.RunID{RunID: runID}, nil)
}

// attachCall asks for a run's events and applies the answer as it is read,
// before the events the daemon pushes after it: applied later, they would
// come after events that followed them.
func (c *Client) attachCall(ctx context.Context, method string, params any, apply func(attached) *Run) (*Run, error) {
	type outcome struct {
		run *Run
		err error
	}
	done := make(chan outcome, 1)
	id, err := c.send(ctx, method, params, func(f wire.Frame) {
		var got attached
		var out outcome
		if out.err = result(f, &got); out.err == nil {
			out.run = apply(got)
		}
		select {
		case done <- out:
		default:
		}
	})
	if err != nil {
		return nil, err
	}
	select {
	case out := <-done:
		return out.run, out.err
	case <-ctx.Done():
		c.Go(wire.Cancel, wire.CancelParams{ID: id}, func(error) {})
		return nil, ctx.Err()
	}
}

// Start starts a run and attaches to it at once.
func (c *Client) Start(ctx context.Context, task core.Task) (*Run, error) {
	files, err := c.portable(task.Files)
	if err != nil {
		return nil, err
	}
	task.Files = files
	return c.attachCall(ctx, wire.RunStart, wire.NewTask(task), c.adopt)
}

func (c *Client) adopt(got attached) *Run {
	r := &Run{c: c, id: got.RunID}
	c.mu.Lock()
	if existing := c.runs[got.RunID]; existing != nil {
		c.mu.Unlock()
		return existing
	}
	c.runs[got.RunID] = r
	c.mu.Unlock()
	r.setState(got.State)
	r.deliver(got.Events)
	return r
}

// reattach picks the run up after the link dropped, from the last event the
// frontend has.
func (r *Run) reattach(ctx context.Context) {
	r.mu.Lock()
	params := wire.AttachParams{RunID: r.id, Since: r.last, Stretch: r.stretch}
	r.mu.Unlock()
	_, err := r.c.attachCall(ctx, wire.RunAttach, params, func(got attached) *Run {
		r.setState(got.State)
		r.deliver(got.Events)
		return r
	})
	if errors.Is(err, core.ErrNotFound) {
		r.end()
		return
	}
	if err != nil {
		r.c.log.Debug("daemon client: attach again", "run", r.id, "error", err)
	}
}

func (r *Run) deliver(events []wire.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, sent := range events {
		if sent.Seq != 0 && sent.Seq <= r.last {
			continue
		}
		event := sent.Core()
		r.stretch.Add(event)
		if event.Seq != 0 {
			r.last = event.Seq
		}
		if !r.subscribed {
			r.backlog = append(r.backlog, event)
			continue
		}
		for _, s := range r.streams {
			s.push(event)
		}
	}
}

func (r *Run) setState(state wire.RunState) {
	r.mu.Lock()
	r.state = state.State
	if state.Checkpoint != nil {
		r.checkpoint = *state.Checkpoint
	}
	closed := state.State.Status == core.StatusClosed
	r.mu.Unlock()
	if closed {
		r.end()
	}
}

// end closes every stream once it delivered what it holds.
func (r *Run) end() {
	r.mu.Lock()
	r.ended = true
	streams := r.streams
	r.mu.Unlock()
	for _, s := range streams {
		s.end()
	}
	r.c.mu.Lock()
	if r.c.runs[r.id] == r {
		delete(r.c.runs, r.id)
	}
	r.c.mu.Unlock()
}

// drop stops every stream at once, delivered or not, as the frontend is
// leaving.
func (r *Run) drop() {
	r.mu.Lock()
	streams := r.streams
	r.streams = nil
	r.ended = true
	r.mu.Unlock()
	for _, s := range streams {
		s.once.Do(func() { close(s.stop) })
	}
}

func (r *Run) ID() string { return r.id }

// Subscribe streams the run's events; the first stream starts with the ones
// that came before it.
func (r *Run) Subscribe() *Stream {
	s := newStream(r)
	r.mu.Lock()
	if !r.subscribed {
		r.subscribed = true
		s.push(r.backlog...)
		r.backlog = nil
	}
	r.streams = append(r.streams, s)
	ended := r.ended
	r.mu.Unlock()
	if ended {
		s.end()
	}
	return s
}

func (r *Run) forget(s *Stream) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, x := range r.streams {
		if x == s {
			r.streams = append(r.streams[:i], r.streams[i+1:]...)
			return
		}
	}
}

func (r *Run) State() core.State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

func (r *Run) Activity() core.Activity { return r.State().Activity }

func (r *Run) Checkpoint() core.Checkpoint {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checkpoint
}

func (r *Run) input(ctx context.Context, method, text string, with core.Attached) error {
	files, err := r.c.portable(with.Files)
	if err != nil {
		return err
	}
	return r.c.Call(ctx, method, wire.InputParams{RunID: r.id, Text: text, Images: with.Images, Files: files}, nil)
}

func (r *Run) Steer(ctx context.Context, text string) error {
	return r.input(ctx, wire.RunSteer, text, core.Attached{})
}

func (r *Run) FollowUp(ctx context.Context, text string) error {
	return r.input(ctx, wire.RunFollowUp, text, core.Attached{})
}

func (r *Run) SteerWith(ctx context.Context, text string, with core.Attached) error {
	return r.input(ctx, wire.RunSteer, text, with)
}

func (r *Run) FollowUpWith(ctx context.Context, text string, with core.Attached) error {
	return r.input(ctx, wire.RunFollowUp, text, with)
}

func (r *Run) ClearQueue(ctx context.Context) (core.Queue, error) {
	var queue core.Queue
	err := r.c.Call(ctx, wire.RunClear, wire.RunID{RunID: r.id}, &queue)
	return queue, err
}

func (r *Run) Abort(ctx context.Context) error {
	return r.c.Call(ctx, wire.RunAbort, wire.RunID{RunID: r.id}, nil)
}

// RespondPermission answers without waiting; the daemon applies answers in
// the order they were given.
func (r *Run) RespondPermission(requestID, optionID string) error {
	r.c.Go(wire.RunPermit, wire.PermitParams{RunID: r.id, RequestID: requestID, OptionID: optionID}, nil)
	return nil
}

// RespondUI answers without waiting, like RespondPermission.
func (r *Run) RespondUI(id, value string, ok bool) error {
	r.c.Go(wire.RunAnswer, wire.AnswerParams{RunID: r.id, ID: id, Value: value, OK: ok}, nil)
	return nil
}

func (r *Run) SetModel(ctx context.Context, model string) error {
	return r.c.Call(ctx, wire.RunModel, wire.ValueParams{RunID: r.id, Value: model}, nil)
}

func (r *Run) Unpin(ctx context.Context) error {
	return r.c.Call(ctx, wire.RunUnpin, wire.RunID{RunID: r.id}, nil)
}

func (r *Run) SetEffort(ctx context.Context, effort string) error {
	return r.c.Call(ctx, wire.RunEffort, wire.ValueParams{RunID: r.id, Value: effort}, nil)
}

// Close ends the run in the daemon, for every frontend.
func (r *Run) Close(ctx context.Context) error {
	err := r.c.Call(ctx, wire.RunClose, wire.RunID{RunID: r.id}, nil)
	if err == nil || errors.Is(err, core.ErrNotFound) {
		r.end()
		return nil
	}
	return err
}

// Rename names the run for every frontend, without waiting.
func (r *Run) Rename(title string) {
	r.c.Go(wire.RunRename, wire.ValueParams{RunID: r.id, Value: title}, nil)
}

// Detach stops following the run; it goes on in the daemon.
func (r *Run) Detach() {
	r.c.Go(wire.RunDetach, wire.RunID{RunID: r.id}, func(error) {})
	r.drop()
	r.c.mu.Lock()
	if r.c.runs[r.id] == r {
		delete(r.c.runs, r.id)
	}
	r.c.mu.Unlock()
}

// portable makes files that go by path go by content when the daemon cannot
// read this machine's files.
func (c *Client) portable(files []core.Attachment) ([]core.Attachment, error) {
	if len(files) == 0 || c.Local() {
		return files, nil
	}
	out := make([]core.Attachment, len(files))
	for i, file := range files {
		out[i] = file
		if file.Path == "" {
			continue
		}
		info, err := os.Stat(file.Path)
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			return nil, fmt.Errorf("%s is a folder, which only a daemon on this machine can read", file.Path)
		}
		data, err := os.ReadFile(file.Path)
		if err != nil {
			return nil, err
		}
		out[i] = core.Attachment{Label: file.Label, Name: filepath.Base(file.Path), Content: string(data)}
	}
	return out, nil
}

// Stream is a run's events in order. However far behind its reader is,
// nothing is dropped: what the reader has not taken yet waits here.
type Stream struct {
	run  *Run
	ch   chan core.Event
	stop chan struct{}
	wake chan struct{}
	once sync.Once

	mu    sync.Mutex
	queue []core.Event
	ended bool
}

func newStream(r *Run) *Stream {
	s := &Stream{run: r, ch: make(chan core.Event, 64), stop: make(chan struct{}), wake: make(chan struct{}, 1)}
	r.c.wg.Go(s.pump)
	return s
}

func (s *Stream) Events() <-chan core.Event { return s.ch }

func (s *Stream) Unsubscribe() {
	s.once.Do(func() { close(s.stop) })
	s.run.forget(s)
}

func (s *Stream) push(events ...core.Event) {
	if len(events) == 0 {
		return
	}
	s.mu.Lock()
	s.queue = append(s.queue, events...)
	s.mu.Unlock()
	s.signal()
}

func (s *Stream) end() {
	s.mu.Lock()
	s.ended = true
	s.mu.Unlock()
	s.signal()
}

func (s *Stream) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// pump is the only one to send on ch and to close it.
func (s *Stream) pump() {
	defer close(s.ch)
	for {
		s.mu.Lock()
		if len(s.queue) == 0 {
			s.queue = nil
			ended := s.ended
			s.mu.Unlock()
			if ended {
				return
			}
			select {
			case <-s.wake:
				continue
			case <-s.stop:
				return
			}
		}
		event := s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()
		select {
		case s.ch <- event:
		case <-s.stop:
			return
		}
	}
}
