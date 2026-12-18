package app

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// linger is how long a screen waits for a frontend that left it.
const linger = 15 * time.Minute

// Screens are the screens of all frontends.
type Screens struct {
	ctx     context.Context
	options Options
	viewers *preview.Viewers
	linger  time.Duration

	mu   sync.Mutex
	open map[string]*Screen
}

// Screen is one of them, and who is looking at it.
type Screen struct {
	*Session
	all  *Screens
	id   string
	run  string
	eyes []*eye
	gone *time.Timer
	// taken is the number of the last event that was taken from its
	// frontend, which sends one again when it does not know.
	taken uint64
}

type eye struct {
	viewer preview.Viewer
	leave  func()
}

// NewScreens makes screens with options, until ctx ends. viewers is told who
// looks at each run.
func NewScreens(ctx context.Context, options Options, viewers *preview.Viewers) *Screens {
	if viewers == nil {
		viewers = preview.NewViewers()
	}
	return &Screens{ctx: ctx, options: options, viewers: viewers, linger: linger, open: map[string]*Screen{}}
}

// Open is the screen a frontend began before, or a new one, with one more
// viewer until leave.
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
		if slots, err := options.Config.Chains(); err == nil {
			for _, slot := range slots {
				if slot.Name == spec.Primary.String() && len(slot.List) > 0 {
					options.Model = slot.List[0]
				}
			}
		}
		if entries, err := options.Config.Settings(); err == nil {
			for _, entry := range entries {
				switch entry.Key {
				case "default.effort":
					options.Effort = entry.Value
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

// shows counts the viewers of the run on the screen as its.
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

// Run is the run on the screen; empty when there is none.
func (s *Screen) Run() string {
	s.all.mu.Lock()
	defer s.all.mu.Unlock()
	return s.run
}

// Take takes an event that its frontend gave the number n, unless it has.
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

// TakeEvent takes an event from a frontend that reached the daemon from this
// machine or not.
func (s *Screen) TakeEvent(n uint64, ev view.Event, local bool) {
	s.Take(n, frontendEvent{event: ev, local: local})
}

// Count is how many screens are open.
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

// Quit ends the screen now, when its frontend closed for good.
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

// Watched says whether somebody looks at the run.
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

// Tell brings every screen what happened.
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

// Close ends every screen, after their context ended.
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
