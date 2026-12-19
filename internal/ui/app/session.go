package app

import (
	"context"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// Session is an App at work: what a frontend is attached to. It goes on for
// a while without one, so that a frontend whose link dropped comes back to
// the screen it had.
type Session struct {
	app    *App
	msgs   chan Msg
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	// over is closed when the loop ended.
	over chan struct{}

	mu sync.Mutex
	// kept are the last patches, of which the last one is number seq.
	kept   []view.Patch
	oldest int
	seq    uint64
	// whole is the screen as of seq.
	whole *view.Screen
	// wake is closed and replaced when there are patches to fetch.
	wake chan struct{}
}

// maxKept is how many patches a frontend can have missed without needing the
// whole screen again.
const maxKept = 2000

// frame is how long changes are gathered into one step of the screen, so
// that a model that streams fast does not send a message for every word.
const frame = 25 * time.Millisecond

// Start has an App work until ctx ends or Close.
func Start(ctx context.Context, opts Options) *Session {
	ctx, cancel := context.WithCancel(ctx)
	s := &Session{msgs: make(chan Msg, 64), ctx: ctx, cancel: cancel, whole: view.NewScreen(), wake: make(chan struct{}), over: make(chan struct{})}
	// Numbers go on from those of a daemon before this one, so that one a
	// frontend still has from it means nothing here.
	s.seq = uint64(time.Now().UnixMicro())
	s.app = New(ctx, opts)
	s.wg.Go(s.loop)
	return s
}

// Close ends the session; the run it shows goes on.
func (s *Session) Close() {
	s.cancel()
	s.wg.Wait()
	s.releaseQueued()
}

// Send brings the session what happened.
func (s *Session) Send(msg Msg) {
	if !s.send(msg) {
		s.releaseMsg(msg)
	}
}

func (s *Session) send(msg Msg) bool {
	select {
	case <-s.ctx.Done():
		return false
	default:
	}
	select {
	case s.msgs <- msg:
		return true
	case <-s.ctx.Done():
		return false
	}
}

func (s *Session) releaseMsg(msg Msg) {
	if started, ok := msg.(runStartedMsg); ok {
		s.app.releaseStream(started.sub)
	}
}

func (s *Session) releaseQueued() {
	for {
		select {
		case msg := <-s.msgs:
			s.releaseMsg(msg)
		default:
			return
		}
	}
}

// bye is the last message of a frontend that closes for good.
type bye struct{}

// Leave ends the session after what it was told before.
func (s *Session) Leave() {
	s.Send(bye{})
	select {
	case <-s.over:
	case <-s.ctx.Done():
	}
	s.Close()
}

func (s *Session) loop() {
	defer func() {
		s.app.releaseStream(s.app.sub)
		s.app.sub = nil
		s.releaseQueued()
		close(s.over)
	}()
	s.do(s.app.begin())
	s.show()
	// tick paints again when the time alone changes what the screen says.
	tick := time.NewTimer(time.Hour)
	defer tick.Stop()
	for {
		tick.Reset(s.app.untilTick())
		select {
		case msg := <-s.msgs:
			if _, last := msg.(bye); last {
				return
			}
			s.take(msg)
		case <-tick.C:
			s.take(tickMsg{})
		case <-s.ctx.Done():
			return
		}
		// What comes within a frame goes out together.
		timer := time.NewTimer(frame)
	gather:
		for {
			select {
			case msg := <-s.msgs:
				if _, last := msg.(bye); last {
					timer.Stop()
					return
				}
				acted := false
				switch msg.(type) {
				case view.Event, frontendEvent:
					acted = true
				}
				s.take(msg)
				if acted {
					break gather // the user waits for this
				}
			case <-timer.C:
				break gather
			case <-s.ctx.Done():
				timer.Stop()
				return
			}
		}
		timer.Stop()
		s.show()
	}
}

func (s *Session) take(msg Msg) { s.do(s.app.step(msg)) }

// do has cmd done beside the loop.
func (s *Session) do(cmd Cmd) {
	if cmd == nil {
		return
	}
	s.wg.Go(func() { s.perform(cmd) })
}

func (s *Session) perform(cmd Cmd) {
	switch msg := cmd().(type) {
	case nil:
	case batchMsg:
		var wg sync.WaitGroup
		for _, one := range msg {
			wg.Go(func() { s.perform(one) })
		}
		wg.Wait()
	case sequenceMsg:
		for _, one := range msg {
			if one != nil {
				s.perform(one)
			}
		}
	default:
		if !s.send(msg) {
			s.releaseMsg(msg)
		}
	}
}

// show paints the screen and hands out what changed.
func (s *Session) show() {
	s.app.paint()
	if s.app.tick.Lapsed {
		s.do(s.app.follow())
	}
	patches := s.app.take()
	if len(patches) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, patch := range patches {
		s.whole.Apply(patch)
		if len(s.kept) < maxKept {
			s.kept = append(s.kept, patch)
		} else {
			s.kept[s.oldest] = patch
			s.oldest = (s.oldest + 1) % maxKept
		}
	}
	s.seq += uint64(len(patches))
	close(s.wake)
	s.wake = make(chan struct{})
}

// Since is what changed after patch number seq, or the whole screen when
// that is too long ago or seq is 0, with the number of the last one. wake is
// closed when there is more.
func (s *Session) Since(seq uint64) (patches []view.Patch, last uint64, wake <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	missed := s.seq - seq
	switch {
	case seq > s.seq || seq == 0 && s.seq > 0 || missed > uint64(len(s.kept)):
		patches = s.whole.Whole()
	case missed > 0:
		start := (s.oldest + len(s.kept) - int(missed)) % len(s.kept)
		patches = make([]view.Patch, missed)
		n := copy(patches, s.kept[start:])
		copy(patches[n:], s.kept)
	}
	return patches, s.seq, s.wake
}

// Node is a part of the screen as it is; nil when it is not there.
func (s *Session) Node(id string) *view.Node {
	s.mu.Lock()
	defer s.mu.Unlock()
	node := s.whole.Find(id)
	if node == nil {
		return nil
	}
	own := view.Clone([]view.Node{*node})[0]
	return &own
}

// Done is closed when the session ended.
func (s *Session) Done() <-chan struct{} { return s.ctx.Done() }
