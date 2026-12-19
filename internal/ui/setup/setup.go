// Package setup gets endmin ready with as little asked of the user as can be.
// It finds out by itself what is there and what is missing, and asks for the
// rest one question at a time: when the user first comes, when they want to,
// or when a run cannot go on without.
//
// All of it happens in the daemon. A frontend shows Status, draws the one
// question a step has in the way of its kind, and sends back the answer; it
// knows nothing of what is being set up.
package setup

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

// State is how far a step is.
type State string

const (
	// Todo is a step nobody took yet.
	Todo State = "todo"
	// Asking is a step with a question for the user.
	Asking State = "asking"
	// Working is a step that goes on by itself.
	Working State = "working"
	Done    State = "done"
	// Skipped is a step the user does not want; it can still be opened.
	Skipped State = "skipped"
)

// Kind is how a question is answered.
type Kind string

const (
	// Choice is answered with the ID of one of Options.
	Choice Kind = "choice"
	// Text is answered with a line of text, Default unless changed.
	Text Kind = "text"
	// Secret is Text not to be shown or kept.
	Secret Kind = "secret"
	// Link is a page to open. It needs no answer: the step goes on when the
	// user is done there. With Paste set, what the page gives can be
	// brought here too.
	Link Kind = "link"
)

// Option is an answer to a Choice.
type Option struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Note  string `json:"note,omitempty"`
	// Doc explains the option while it is the one picked.
	Doc string `json:"doc,omitempty"`
	// Group heads the options from this one to the next that names one.
	Group string `json:"group,omitempty"`
}

// Question is what a step wants to know.
type Question struct {
	// ID names this question: an answer to another one is not taken.
	ID     string `json:"id"`
	Kind   Kind   `json:"kind"`
	Prompt string `json:"prompt"`
	// Note explains, in a sentence or two.
	Note    string   `json:"note,omitempty"`
	Options []Option `json:"options,omitempty"`
	Default string   `json:"default,omitempty"`
	// URL is a page the answer comes from; for a Link, the page itself.
	URL string `json:"url,omitempty"`
	// Code is to be typed on the page.
	Code string `json:"code,omitempty"`
	// Paste says what of the page can be brought here, when a Link takes it.
	Paste string `json:"paste,omitempty"`
	// PasteSecret says not to show it.
	PasteSecret bool `json:"pasteSecret,omitempty"`
	// Error is what was wrong with the last answer.
	Error string `json:"error,omitempty"`
}

// Step is one thing to set up, as frontends see it.
type Step struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Why says what it is good for.
	Why string `json:"why"`
	// Required steps have to be done before endmin is of use.
	Required bool  `json:"required,omitempty"`
	State    State `json:"state"`
	// Detail is how it stands: who is signed in, or what went wrong.
	Detail string `json:"detail,omitempty"`
	// Wanted says what waits for this step right now; empty when nothing.
	Wanted   string    `json:"wanted,omitempty"`
	Question *Question `json:"question,omitempty"`
}

// Status is all there is to show.
type Status struct {
	Steps []Step `json:"steps"`
	// Open asks frontends to show the steps without being asked to: the user
	// is new here, or something waits for them.
	Open bool `json:"open,omitempty"`
	// Ready says everything required is done.
	Ready bool `json:"ready"`
}

// Task is the work behind a step.
type Task struct {
	ID, Title, Why string
	Required       bool
	// Check says whether the step is done, and how it stands. It is asked
	// often, so it is quick or remembers.
	Check func(ctx context.Context) (done bool, detail string)
	// Run takes the step, asking what it has to.
	Run func(ctx context.Context, talk *Talk) error
}

// ErrSkipped is the answer of a user who does not want a step.
var ErrSkipped = errors.New("the user does not want this now")

// Engine takes the steps.
type Engine struct {
	log  *slog.Logger
	file string
	ctx  context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup

	mu      sync.Mutex
	steps   []*step
	seen    bool
	changed func()
}

type step struct {
	task Task
	// checked and detail are what Check said last.
	// checked says it is known how the step stands.
	checked  bool
	done     bool
	detail   string
	skipped  bool
	failure  string
	talk     *Talk
	question *Question
	// wanted are what waits for the step.
	wanted  map[int]string
	waiters int
	// over is closed and replaced each time the step was taken or left.
	over chan struct{}
}

// kept is what the engine remembers in its file.
type kept struct {
	Seen    bool     `json:"seen"`
	Skipped []string `json:"skipped,omitempty"`
}

// New makes an engine that remembers what was skipped in dir, for tasks in
// the order they are shown. changed is called whenever Status may have.
func New(ctx context.Context, dir string, tasks []Task, changed func(), log *slog.Logger) *Engine {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if changed == nil {
		changed = func() {}
	}
	ctx, stop := context.WithCancel(ctx)
	e := &Engine{log: log, file: filepath.Join(dir, "setup.json"), ctx: ctx, stop: stop, changed: changed}
	var was kept
	if data, err := os.ReadFile(e.file); err == nil {
		if err := json.Unmarshal(data, &was); err != nil {
			log.Warn("setup: read what was skipped", "error", err)
		}
	}
	e.seen = was.Seen
	for _, task := range tasks {
		e.add(task, slices.Contains(was.Skipped, task.ID))
	}
	e.wg.Go(e.watch)
	return e
}

// Close ends every step being taken.
func (e *Engine) Close() error {
	e.stop()
	e.wg.Wait()
	return nil
}

func (e *Engine) add(task Task, skipped bool) *step {
	s := &step{task: task, skipped: skipped, wanted: map[int]string{}, over: make(chan struct{})}
	e.steps = append(e.steps, s)
	return s
}

const checkEvery = 3 * time.Second

// watch notices what is done elsewhere, such as gh signed in by hand.
func (e *Engine) watch() {
	ticker := time.NewTicker(checkEvery)
	defer ticker.Stop()
	for {
		e.Check(e.ctx)
		select {
		case <-ticker.C:
		case <-e.ctx.Done():
			return
		}
	}
}

// Check looks at once at how every step stands.
func (e *Engine) Check(ctx context.Context) {
	e.mu.Lock()
	steps := slices.Clone(e.steps)
	e.mu.Unlock()
	// Some ask the network, which the others do not wait for.
	var wg sync.WaitGroup
	for _, s := range steps {
		wg.Go(func() { e.check(ctx, s) })
	}
	wg.Wait()
}

func (e *Engine) check(ctx context.Context, s *step) {
	done, detail := s.task.Check(ctx)
	if ctx.Err() != nil {
		return
	}
	e.mu.Lock()
	moved := !s.checked || done != s.done || detail != s.detail
	s.checked = true
	if moved {
		s.done, s.detail = done, detail
		if done {
			e.finish(s)
		}
	}
	e.mu.Unlock()
	if moved {
		e.changed()
	}
}

// finish tells whoever waits that the step was taken or left.
func (e *Engine) finish(s *step) {
	close(s.over)
	s.over = make(chan struct{})
}

func (e *Engine) find(id string) *step {
	for _, s := range e.steps {
		if s.task.ID == id {
			return s
		}
	}
	return nil
}

// Status is how everything stands.
func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	known := true
	out := Status{Ready: true, Steps: make([]Step, 0, len(e.steps))}
	for _, s := range e.steps {
		shown := Step{ID: s.task.ID, Title: s.task.Title, Why: s.task.Why, Required: s.task.Required, State: Todo, Detail: cmp.Or(s.failure, s.detail), Question: s.question}
		switch {
		case s.question != nil:
			shown.State = Asking
		case s.talk != nil:
			shown.State, shown.Detail = Working, s.talk.doing
		case !s.checked:
			shown.State, shown.Detail = Working, "Looking"
		case s.done:
			shown.State, shown.Detail = Done, s.detail
		case s.skipped:
			shown.State = Skipped
		}
		for _, why := range s.wanted {
			if shown.Wanted == "" || why < shown.Wanted {
				shown.Wanted = why
			}
		}
		known = known && s.checked
		if s.task.Required && !s.done {
			out.Ready = false
		}
		out.Open = out.Open || shown.Wanted != "" && !s.done
		out.Steps = append(out.Steps, shown)
	}
	// Nobody is bothered before it is known that there is a reason to.
	out.Open = out.Open || known && !e.seen
	return out
}

// Start takes a step, from its beginning when it was being taken.
func (e *Engine) Start(id string) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	e.mu.Lock()
	s := e.find(id)
	if s != nil {
		e.start(s)
	}
	e.mu.Unlock()
	if s == nil {
		return fmt.Errorf("there is no step %q", id)
	}
	e.changed()
	return nil
}

func (e *Engine) start(s *step) {
	if s.talk != nil {
		s.talk.cancel()
	}
	ctx, cancel := context.WithCancel(e.ctx)
	talk := &Talk{e: e, s: s, ctx: ctx, cancel: cancel, answers: make(chan string)}
	s.talk, s.question, s.failure, s.skipped = talk, nil, "", false
	e.wg.Go(func() {
		defer cancel()
		err := s.task.Run(ctx, talk)
		var done bool
		var detail string
		if ctx.Err() == nil {
			done, detail = s.task.Check(ctx)
			// Connecting a provider can also select the main model. Refresh
			// related requirements before returning to the checklist.
			if done && s.task.Required {
				e.mu.Lock()
				steps := slices.Clone(e.steps)
				e.mu.Unlock()
				for _, other := range steps {
					if other != s && other.task.Required {
						e.check(ctx, other)
					}
				}
			}
		}
		e.mu.Lock()
		if s.talk != talk {
			e.mu.Unlock()
			return // taken from its beginning again
		}
		s.talk, s.question = nil, nil
		if ctx.Err() == nil {
			s.done, s.detail = done, detail
		}
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, ErrSkipped) {
			s.failure = err.Error()
			e.log.Info("setup: a step failed", "step", s.task.ID, "error", err)
		}
		e.finish(s)
		e.mu.Unlock()
		e.changed()
	})
}

// Answer answers the question of a step. An answer to a question that is no
// longer asked, such as one another frontend answered, is let go.
func (e *Engine) Answer(id, question, value string) error {
	e.mu.Lock()
	s := e.find(id)
	if s == nil {
		e.mu.Unlock()
		return fmt.Errorf("there is no step %q", id)
	}
	talk := s.talk
	if talk == nil || s.question == nil || s.question.ID != question {
		e.mu.Unlock()
		return nil
	}
	s.question = nil
	e.mu.Unlock()
	e.changed()
	select {
	case talk.answers <- value:
	case <-talk.ctx.Done():
	}
	return nil
}

// Leave stops taking a step; with skip the user does not want it at all.
func (e *Engine) Leave(id string, skip bool) error {
	e.mu.Lock()
	s := e.find(id)
	if s == nil {
		e.mu.Unlock()
		return fmt.Errorf("there is no step %q", id)
	}
	if s.talk != nil {
		s.talk.cancel()
	}
	s.talk, s.question = nil, nil
	s.skipped = skip && !s.task.Required
	if skip {
		clear(s.wanted)
	}
	e.finish(s)
	err := e.keep()
	e.mu.Unlock()
	e.changed()
	return err
}

// Seen notes that the user has been through the steps, so that they no
// longer open by themselves.
func (e *Engine) Seen() error {
	e.mu.Lock()
	e.seen = true
	err := e.keep()
	e.mu.Unlock()
	e.changed()
	return err
}

func (e *Engine) keep() error {
	was := kept{Seen: e.seen}
	for _, s := range e.steps {
		if s.skipped {
			was.Skipped = append(was.Skipped, s.task.ID)
		}
	}
	data, err := json.Marshal(was)
	if err != nil {
		return err
	}
	return fileio.WriteAtomic(e.file, data, 0o600)
}

// Need has the user take a step because something waits for it, which why
// says in a few words. It returns nil once the step is done, and ErrSkipped
// when the user says no.
func (e *Engine) Need(ctx context.Context, id, why string) error {
	e.mu.Lock()
	s := e.find(id)
	if s == nil {
		e.mu.Unlock()
		return fmt.Errorf("there is no step %q", id)
	}
	if s.done {
		e.mu.Unlock()
		return nil
	}
	s.waiters++
	waiter := s.waiters
	s.wanted[waiter] = why
	if s.talk == nil {
		e.start(s)
	}
	e.mu.Unlock()
	e.changed()
	defer func() {
		e.mu.Lock()
		delete(s.wanted, waiter)
		e.mu.Unlock()
		e.changed()
	}()
	for {
		e.mu.Lock()
		over, done, waiting, failure := s.over, s.done, s.talk != nil, s.failure
		_, wanted := s.wanted[waiter]
		e.mu.Unlock()
		switch {
		case done:
			return nil
		case wanted && !waiting && failure != "":
			return errors.New(failure)
		case !wanted || !waiting:
			return ErrSkipped
		}
		select {
		case <-over:
		case <-ctx.Done():
			return ctx.Err()
		case <-e.ctx.Done():
			return e.ctx.Err()
		}
	}
}

// Add adds a step while the engine runs, when there is none of its ID.
func (e *Engine) Add(task Task) {
	e.mu.Lock()
	if e.find(task.ID) == nil {
		e.add(task, false)
	}
	e.mu.Unlock()
	e.changed()
}

// Talk is a step's conversation with the user.
type Talk struct {
	e       *Engine
	s       *step
	ctx     context.Context
	cancel  context.CancelFunc
	answers chan string
	asked   int
	doing   string
}

// Doing says what goes on while nothing is asked.
func (t *Talk) Doing(what string) {
	t.e.mu.Lock()
	t.doing = what
	t.e.mu.Unlock()
	t.e.changed()
}

func (t *Talk) pose(q Question) {
	t.e.mu.Lock()
	if t.s.talk == t {
		t.asked++
		q.ID = t.s.task.ID + "-" + strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + strconv.Itoa(t.asked)
		t.s.question = &q
	}
	t.e.mu.Unlock()
	t.e.changed()
}

// Ask puts a question until accept, when given, takes its answer. What it
// says is wrong with one is shown beside the question.
func (t *Talk) Ask(q Question, accept func(answer string) error) (string, error) {
	for {
		t.pose(q)
		select {
		case answer := <-t.answers:
			if q.Kind == Choice && !slices.ContainsFunc(q.Options, func(o Option) bool { return o.ID == answer }) {
				q.Error = "Pick one of these."
				continue
			}
			if accept == nil {
				return answer, nil
			}
			err := accept(answer)
			if err == nil {
				return answer, nil
			}
			if t.ctx.Err() != nil {
				return "", t.ctx.Err()
			}
			q.Error = err.Error()
			if q.Kind == Text {
				q.Default = answer
			}
		case <-t.ctx.Done():
			return "", t.ctx.Err()
		}
	}
}

// Choose asks for one of options.
func (t *Talk) Choose(prompt, note string, options []Option) (string, error) {
	return t.Ask(Question{Kind: Choice, Prompt: prompt, Note: note, Options: options}, nil)
}

// Page shows a page to open until wait returns, or until accept takes what
// the user brings from it when q.Paste says they can.
func (t *Talk) Page(q Question, wait func(ctx context.Context) error, accept func(answer string) error) error {
	q.Kind = Link
	ctx, cancel := context.WithCancel(t.ctx)
	defer cancel()
	came := make(chan error, 1)
	if wait != nil {
		t.e.wg.Go(func() { came <- wait(ctx) })
	}
	t.pose(q)
	for {
		select {
		case err := <-came:
			t.e.mu.Lock()
			if t.s.talk == t {
				t.s.question = nil
			}
			t.e.mu.Unlock()
			t.e.changed()
			return err
		case answer := <-t.answers:
			if accept == nil {
				t.pose(q)
				continue
			}
			err := accept(answer)
			if err == nil {
				return nil
			}
			if t.ctx.Err() != nil {
				return t.ctx.Err()
			}
			q.Error = err.Error()
			t.pose(q)
		case <-t.ctx.Done():
			return t.ctx.Err()
		}
	}
}
