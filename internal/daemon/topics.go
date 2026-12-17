package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/gitx"
	"github.com/sonroyaalmerol/endmin-cli/internal/setup"
)

// hub keeps one reader per topic, however many connections watch it.
type hub struct {
	s      *Server
	mu     sync.Mutex
	topics map[string]*topic
	wg     sync.WaitGroup
}

func newHub(s *Server) *hub {
	return &hub{s: s, topics: map[string]*topic{}}
}

func (h *hub) wait() { h.wg.Wait() }

// topic is a value frontends hold a copy of. Each push carries all of it, so
// a connection that is behind gets only the newest.
type topic struct {
	hub   *hub
	id    string
	push  string
	key   string
	every time.Duration
	read  func(context.Context) (any, error)
	kick  chan struct{}
	stop  context.CancelFunc

	mu    sync.Mutex
	value []byte
	sent  map[*conn][]byte
}

func (h *hub) join(c *conn, params wire.TopicParams) (wire.Raw, error) {
	read, push, every, err := h.reader(params)
	if err != nil {
		return nil, err
	}
	id := params.Topic + "\x00" + params.Key
	h.mu.Lock()
	t := h.topics[id]
	if t == nil {
		// A topic outlives the connection that asked for it first.
		ctx, stop := context.WithCancel(context.WithoutCancel(c.ctx))
		t = &topic{hub: h, id: id, push: push, key: params.Key, every: every, read: read, kick: make(chan struct{}, 1), stop: stop, sent: map[*conn][]byte{}}
		h.topics[id] = t
		h.wg.Go(func() { t.watch(ctx) })
	}
	t.mu.Lock()
	_, already := t.sent[c]
	t.sent[c] = nil
	value := t.value
	t.mu.Unlock()
	h.mu.Unlock()
	if !already {
		c.mu.Lock()
		c.topics = append(c.topics, t)
		c.mu.Unlock()
	}
	if value == nil {
		value, err = t.look(c.ctx)
		if err != nil {
			return nil, err
		}
	}
	t.mu.Lock()
	t.sent[c] = value
	t.mu.Unlock()
	return value, nil
}

func (h *hub) kick(topicName, key string) {
	h.mu.Lock()
	t := h.topics[topicName+"\x00"+key]
	h.mu.Unlock()
	if t == nil {
		return
	}
	select {
	case t.kick <- struct{}{}:
	default:
	}
}

func (h *hub) kickAll(topicName string) {
	h.mu.Lock()
	var all []*topic
	for _, t := range h.topics {
		if len(t.id) > len(topicName) && t.id[:len(topicName)+1] == topicName+"\x00" {
			all = append(all, t)
		}
	}
	h.mu.Unlock()
	for _, t := range all {
		select {
		case t.kick <- struct{}{}:
		default:
		}
	}
}

func (t *topic) leave(c *conn) {
	t.mu.Lock()
	delete(t.sent, c)
	empty := len(t.sent) == 0
	t.mu.Unlock()
	if !empty {
		return
	}
	t.hub.mu.Lock()
	if t.hub.topics[t.id] == t {
		t.mu.Lock()
		if len(t.sent) == 0 {
			delete(t.hub.topics, t.id)
			t.stop()
		}
		t.mu.Unlock()
	}
	t.hub.mu.Unlock()
}

// look reads the value now and keeps it.
func (t *topic) look(ctx context.Context) ([]byte, error) {
	value, err := t.read(ctx)
	if err != nil {
		return nil, err
	}
	data, err := wire.Marshal(value)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	t.value = data
	t.mu.Unlock()
	return data, nil
}

func (t *topic) watch(ctx context.Context) {
	ticker := time.NewTicker(t.every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-t.kick:
		}
		if _, err := t.look(ctx); err != nil {
			if ctx.Err() == nil {
				t.hub.s.log.Debug("daemon: read a topic", "topic", t.id, "error", err)
			}
			continue
		}
		t.fanOut()
	}
}

// fanOut pushes the value to every connection that does not have it yet and
// has room for it; the others get the newest value on a later look.
func (t *topic) fanOut() {
	t.mu.Lock()
	value := t.value
	var behind []*conn
	for c, sent := range t.sent {
		if !bytes.Equal(sent, value) {
			behind = append(behind, c)
		}
	}
	t.mu.Unlock()
	for _, c := range behind {
		if !c.tryPush(t.push, t.key, value) {
			continue
		}
		t.mu.Lock()
		if _, ok := t.sent[c]; ok {
			t.sent[c] = value
		}
		t.mu.Unlock()
	}
}

func (c *conn) tryPush(kind, key string, data wire.Raw) bool {
	line, err := wire.Marshal(wire.Frame{Push: kind, Key: key, Data: data})
	if err != nil {
		return false
	}
	select {
	case c.out <- line:
		return true
	default:
		return false
	}
}

func (h *hub) reader(params wire.TopicParams) (func(context.Context) (any, error), string, time.Duration, error) {
	s := h.s
	poll := s.opts.Poll
	switch params.Topic {
	case wire.TopicRuns:
		return func(context.Context) (any, error) { return s.runStates(), nil }, wire.PushRuns, poll, nil
	case wire.TopicConfig:
		return func(ctx context.Context) (any, error) { return s.config(ctx), nil }, wire.PushConfig, 2 * poll, nil
	case wire.TopicSessions:
		return func(context.Context) (any, error) { return s.sessions() }, wire.PushSessions, 2 * poll, nil
	case wire.TopicSetup:
		return func(context.Context) (any, error) {
			if s.opts.Setup == nil {
				return setup.Status{Ready: true}, nil
			}
			return s.opts.Setup.Status(), nil
		}, wire.PushSetup, poll, nil
	case wire.TopicWorkspace:
		if params.Key == "" {
			return nil, "", 0, errors.New("a workspace needs its folder")
		}
		return func(ctx context.Context) (any, error) { return s.workspace(ctx, params.Key) }, wire.PushWorkspace, 3 * poll, nil
	}
	return nil, "", 0, fmt.Errorf("no topic %q", params.Topic)
}

func (s *Server) runStates() []core.State {
	runs := s.opts.Core.Runs()
	out := make([]core.State, 0, len(runs))
	for _, run := range runs {
		out = append(out, run.State())
	}
	return out
}

func (s *Server) sessions() (wire.Sessions, error) {
	runs, err := s.storedRuns("")
	if err != nil || s.opts.Sessions == nil {
		return wire.Sessions{Runs: runs}, err
	}
	all, err := s.opts.Sessions.List("", true)
	return wire.Sessions{All: all, Runs: runs}, err
}

// storedRuns are the saved runs, of cwd or every folder, that are not going
// on, the latest first.
func (s *Server) storedRuns(cwd string) ([]core.StoredRun, error) {
	stored, err := s.opts.Core.StoredRuns()
	if err != nil {
		return nil, err
	}
	out := make([]core.StoredRun, 0, len(stored))
	for _, run := range stored {
		if _, err := s.opts.Core.Run(run.ID); err == nil {
			continue
		}
		if cwd != "" && run.Info.Cwd != cwd {
			continue
		}
		out = append(out, run)
		if len(out) == wire.MaxStoredRuns {
			break
		}
	}
	return out, nil
}

func (s *Server) workspace(ctx context.Context, cwd string) (wire.Workspace, error) {
	out := wire.Workspace{Skills: core.SkillCommands(s.opts.AgentDir, cwd, s.skillSettings())}
	out.Branch = gitx.BranchName(ctx, cwd)
	runs, err := s.storedRuns(cwd)
	if err != nil {
		return out, err
	}
	out.Runs = runs
	if s.opts.Sessions != nil {
		sessions, err := s.opts.Sessions.List(cwd, false)
		if err != nil {
			return out, err
		}
		out.Sessions = sessions
	}
	return out, nil
}

func (s *Server) skillSettings() core.SkillSettings {
	if s.opts.Settings == nil {
		return nil
	}
	return s.opts.Settings
}

// watchRuns looks at the runs topic as soon as a run starts or ends.
func (s *Server) watchRuns(ctx context.Context) {
	sub := s.opts.Core.WatchRuns()
	defer sub.Unsubscribe()
	for {
		select {
		case notice, ok := <-sub.Events():
			if !ok {
				return
			}
			if notice.Type == core.RunClosed && s.opts.Previews != nil {
				s.opts.Previews.RunEnded(notice.RunID)
			}
			s.hub.kick(wire.TopicRuns, "")
			// A run that starts or ends leaves or joins the saved ones.
			s.hub.kick(wire.TopicSessions, "")
			s.hub.kickAll(wire.TopicWorkspace)
		case <-ctx.Done():
			return
		}
	}
}
