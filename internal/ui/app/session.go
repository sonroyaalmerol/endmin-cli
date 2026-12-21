package app

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/sessions"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/preview"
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

const linger = 15 * time.Minute

type Screens struct {
	ctx     context.Context
	options Options
	viewers *preview.Viewers
	linger  time.Duration

	mu   sync.Mutex
	open map[string]*Screen
}

type Screen struct {
	*Session
	all   *Screens
	id    string
	run   string
	eyes  []*eye
	gone  *time.Timer
	taken uint64
}

type eye struct {
	viewer preview.Viewer
	leave  func()
}

func NewScreens(ctx context.Context, options Options, viewers *preview.Viewers) *Screens {
	if viewers == nil {
		viewers = preview.NewViewers()
	}
	return &Screens{ctx: ctx, options: options, viewers: viewers, linger: linger, open: map[string]*Screen{}}
}

func (s *Screens) Open(begin view.Begin, viewer preview.Viewer) (screen *Screen, leave func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	screen = s.open[begin.ID]
	if screen == nil {
		screen = &Screen{all: s, id: begin.ID}
		options := s.begin(begin)
		options.Shows = screen.shows
		screen.Session = Start(s.ctx, options)
		s.open[begin.ID] = screen
	}
	if screen.gone != nil {
		screen.gone.Stop()
		screen.gone = nil
	}
	at := &eye{viewer: viewer, leave: func() {}}
	if screen.run != "" {
		at.leave = s.viewers.Join(screen.run, viewer)
	}
	screen.eyes = append(screen.eyes, at)
	var once sync.Once
	return screen, func() { once.Do(func() { screen.left(at) }) }
}

func (s *Screens) begin(begin view.Begin) Options {
	options := s.options
	if options.Config != nil {
		if entries, err := options.Config.Settings(); err == nil {
			for _, entry := range entries {
				switch entry.Key {
				case "add_dirs":
					if err := json.Unmarshal([]byte(entry.Value), &options.AddDirs); err != nil {
						options.AddDirs = nil
					}
				}
			}
		}
	}
	options.Cwd, options.Pin, options.Prompt = begin.Cwd, begin.Pin, begin.Prompt
	if options.Cwd == "" {
		options.Cwd = options.Home
	}
	if begin.Effort != "" {
		options.Effort = begin.Effort
	}
	if len(begin.AddDirs) > 0 {
		options.AddDirs = begin.AddDirs
	}
	options.Run, options.Continue, options.Resume = begin.Run, begin.Continue, begin.Resume
	if begin.Run != "" {
		options.Prompt = ""
	}
	return options
}

func (s *Screen) shows(run string) {
	s.all.mu.Lock()
	defer s.all.mu.Unlock()
	if s.run == run {
		return
	}
	s.run = run
	for _, at := range s.eyes {
		at.leave()
		at.leave = func() {}
		if run != "" {
			at.leave = s.all.viewers.Join(run, at.viewer)
		}
	}
}

func (s *Screen) Run() string {
	s.all.mu.Lock()
	defer s.all.mu.Unlock()
	return s.run
}

func (s *Screen) Take(n uint64, msg Msg) {
	s.all.mu.Lock()
	again := n != 0 && n <= s.taken
	if n != 0 && !again {
		s.taken = n
	}
	s.all.mu.Unlock()
	if !again {
		s.Send(msg)
	}
}

func (s *Screen) TakeEvent(n uint64, ev view.Event, local bool) {
	s.Take(n, frontendEvent{event: ev, local: local})
}

func (s *Screens) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.open)
}

func (s *Screen) left(at *eye) {
	s.all.mu.Lock()
	defer s.all.mu.Unlock()
	at.leave()
	for i, one := range s.eyes {
		if one == at {
			s.eyes = append(s.eyes[:i], s.eyes[i+1:]...)
			break
		}
	}
	if len(s.eyes) == 0 && s.gone == nil {
		s.gone = time.AfterFunc(s.all.linger, s.expire)
	}
}

func (s *Screen) Quit() {
	s.all.mu.Lock()
	for _, at := range s.eyes {
		at.leave()
		at.leave = func() {}
	}
	s.eyes = nil
	if s.all.open[s.id] == s {
		delete(s.all.open, s.id)
	}
	if s.gone != nil {
		s.gone.Stop()
	}
	s.all.mu.Unlock()
	s.Leave()
}

func (s *Screen) expire() {
	s.all.mu.Lock()
	if len(s.eyes) > 0 || s.all.open[s.id] != s {
		s.all.mu.Unlock()
		return
	}
	delete(s.all.open, s.id)
	s.all.mu.Unlock()
	s.Close()
}

func (s *Screens) Watched(run string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, screen := range s.open {
		if screen.run == run && len(screen.eyes) > 0 {
			return true
		}
	}
	return false
}

func (s *Screens) Tell(msg Msg) {
	s.mu.Lock()
	all := make([]*Screen, 0, len(s.open))
	for _, screen := range s.open {
		all = append(all, screen)
	}
	s.mu.Unlock()
	for _, screen := range all {
		screen.Send(msg)
	}
}

func (s *Screens) Close() {
	s.mu.Lock()
	all := s.open
	s.open = map[string]*Screen{}
	for _, screen := range all {
		if screen.gone != nil {
			screen.gone.Stop()
		}
	}
	s.mu.Unlock()
	for _, screen := range all {
		screen.Close()
	}
}

type Backend interface {
	StartRun(ctx context.Context, task core.Task) (Runner, error)
	Models(ctx context.Context) ([]core.Model, error)
	Quota(ctx context.Context, models []string, fresh bool) ([]core.Quota, error)
	ProviderQuota(ctx context.Context, provider, account string, fresh bool) (core.ProviderQuota, error)
	UseAccount(provider, account string) error
	Accounts() map[string]string
	ContextWindow(model string) int64
	Live() []core.State
	Attach(ctx context.Context, runID string) (Runner, error)
	Stored(cwd string, all bool) []core.StoredRun
	Restore(ctx context.Context, runID string) (Runner, error)
}

type Stream interface {
	Events() <-chan core.Event
	Unsubscribe()
}

type Runner interface {
	ID() string
	SetTitle(title string)
	Attach() ([]core.Event, Stream)
	FollowUp(ctx context.Context, text string) error
	SteerWith(ctx context.Context, text string, with core.Attached) error
	FollowUpWith(ctx context.Context, text string, with core.Attached) error
	ClearQueue(ctx context.Context) (core.Queue, error)
	Abort(ctx context.Context) error
	RespondPermission(requestID, optionID string) error
	RespondUI(id, value string, ok bool) error
	SetModel(ctx context.Context, model string) error
	Unpin(ctx context.Context) error
	SetEffort(ctx context.Context, effort string) error
	State() core.State
	Activity() core.Activity
	Busy() bool
	Checkpoint() core.Checkpoint
	Close(ctx context.Context) error
}

type coreBackend struct{ *core.Core }

func CoreBackend(c *core.Core) Backend { return coreBackend{c} }

type coreRun struct{ *core.Run }

func (r coreRun) Attach() ([]core.Event, Stream) {
	events, sub := r.Run.Attach()
	return events, sub
}

func ran(run *core.Run, err error) (Runner, error) {
	if err != nil {
		return nil, err
	}
	return coreRun{run}, nil
}

func (b coreBackend) StartRun(ctx context.Context, task core.Task) (Runner, error) {
	return ran(b.Core.StartRun(context.WithoutCancel(ctx), task))
}

func (b coreBackend) Live() []core.State {
	var out []core.State
	for _, run := range b.Runs() {
		out = append(out, run.State())
	}
	return out
}

func (b coreBackend) Attach(ctx context.Context, runID string) (Runner, error) {
	if run, err := b.Run(runID); err == nil {
		return coreRun{run}, nil
	}
	return b.Restore(ctx, runID)
}

func (b coreBackend) Restore(ctx context.Context, runID string) (Runner, error) {
	return ran(b.Core.Restore(context.WithoutCancel(ctx), runID))
}

func (b coreBackend) Stored(cwd string, all bool) []core.StoredRun {
	runs, err := b.StoredRuns()
	if err != nil {
		return nil
	}
	runs = slices.DeleteFunc(runs, func(r core.StoredRun) bool {
		_, err := b.Run(r.ID)
		return err == nil || !all && !sessions.SameFolder(r.Info.Cwd, cwd)
	})
	slices.SortFunc(runs, func(x, y core.StoredRun) int { return cmp.Compare(y.Updated.UnixNano(), x.Updated.UnixNano()) })
	return runs
}

func filesOf(files []view.File) (core.Attached, error) {
	var out core.Attached
	for _, file := range files {
		switch {
		case file.Path != "":
			out.Files = append(out.Files, core.Attachment{Label: file.Label, Path: file.Path})
		case strings.HasPrefix(file.Type, "image/"):
			img, err := llm.PrepareImage(file.Data)
			if err != nil {
				return out, fmt.Errorf("%s: %w", file.Name, err)
			}
			out.Images = append(out.Images, img)
		case utf8.Valid(file.Data):
			out.Files = append(out.Files, core.Attachment{Label: file.Label, Name: file.Name, Content: string(file.Data)})
		default:
			return out, fmt.Errorf("%s is neither text nor an image, and it is not on the daemon's machine", file.Name)
		}
	}
	return out, nil
}
