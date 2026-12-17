package setup

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type world struct {
	done atomic.Bool
	said atomic.Pointer[string]
}

func (w *world) task(id string, required bool) Task {
	return Task{ID: id, Title: id, Required: required,
		Check: func(context.Context) (bool, string) {
			if text := w.said.Load(); w.done.Load() && text != nil {
				return true, *text
			}
			return w.done.Load(), ""
		},
		Run: func(ctx context.Context, talk *Talk) error {
			way, err := talk.Choose("How?", "", []Option{{ID: "key"}, {ID: "page"}, {ID: "fail"}})
			if err != nil {
				return err
			}
			switch way {
			case "fail":
				return errors.New("it broke")
			case "page":
				return talk.Page(Question{Prompt: "Go there", URL: "https://example.com", Paste: "the code"}, func(ctx context.Context) error {
					<-ctx.Done()
					return ctx.Err()
				}, func(code string) error {
					if code != "right" {
						return errors.New("wrong code")
					}
					w.done.Store(true)
					return nil
				})
			}
			key, err := talk.Ask(Question{Kind: Text, Prompt: "Key"}, func(key string) error {
				if key != "good" {
					return errors.New("bad key")
				}
				return nil
			})
			if err != nil {
				return err
			}
			w.said.Store(&key)
			w.done.Store(true)
			return nil
		}}
}

func stepOf(e *Engine, id string) Step {
	for _, s := range e.Status().Steps {
		if s.ID == id {
			return s
		}
	}
	return Step{}
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// asked waits for a question with prompt that says problem.
func asked(t *testing.T, e *Engine, id, prompt, problem string) Question {
	t.Helper()
	var q Question
	until(t, prompt, func() bool {
		s := stepOf(e, id)
		if s.Question == nil || s.Question.Prompt != prompt || s.Question.Error != problem {
			return false
		}
		q = *s.Question
		return true
	})
	return q
}

func TestAStepIsAConversation(t *testing.T) {
	w := &world{}
	e := New(t.Context(), t.TempDir(), []Task{w.task("a", true)}, nil, nil)
	defer func() { _ = e.Close() }()
	until(t, "it to open for a new user", func() bool { s := e.Status(); return s.Open && !s.Ready })
	if err := e.Start("a"); err != nil {
		t.Fatal(err)
	}
	how := asked(t, e, "a", "How?", "")
	if err := e.Answer("a", "another question", "key"); err != nil {
		t.Fatal(err)
	}
	if q := stepOf(e, "a").Question; q == nil || q.ID != how.ID {
		t.Fatal("an answer to another question was taken")
	}
	if err := e.Answer("a", how.ID, "nonsense"); err != nil {
		t.Fatal(err)
	}
	how = asked(t, e, "a", "How?", "Pick one of these.")
	if err := e.Answer("a", how.ID, "key"); err != nil {
		t.Fatal(err)
	}
	key := asked(t, e, "a", "Key", "")
	if err := e.Answer("a", key.ID, "oops"); err != nil {
		t.Fatal(err)
	}
	key = asked(t, e, "a", "Key", "bad key")
	if key.Default != "oops" {
		t.Errorf("what was typed is lost: %+v", key)
	}
	if err := e.Answer("a", key.ID, "good"); err != nil {
		t.Fatal(err)
	}
	until(t, "the step to be done", func() bool { return stepOf(e, "a").State == Done })
	if s := stepOf(e, "a"); s.Detail != "good" || s.Question != nil {
		t.Fatalf("step = %+v", s)
	}
	if s := e.Status(); !s.Ready || !s.Open {
		t.Fatalf("status = %+v, want ready, and open until seen", s)
	}
	if err := e.Seen(); err != nil {
		t.Fatal(err)
	}
	if e.Status().Open {
		t.Fatal("it opens by itself though the user has been through it")
	}
}

func TestWhatWaitsForAStepHasItAsked(t *testing.T) {
	dir := t.TempDir()
	w := &world{}
	e := New(t.Context(), dir, []Task{w.task("a", false)}, nil, nil)
	if err := e.Seen(); err != nil {
		t.Fatal(err)
	}
	waits := make(chan error, 1)
	need := func() { waits <- e.Need(t.Context(), "a", "git needs to sign in") }
	go need()
	q := asked(t, e, "a", "How?", "")
	if s := e.Status(); !s.Open || s.Steps[0].Wanted != "git needs to sign in" {
		t.Fatalf("status = %+v, want it to open and say why", s)
	}
	// The user says no.
	if err := e.Leave("a", true); err != nil {
		t.Fatal(err)
	}
	if err := <-waits; !errors.Is(err, ErrSkipped) {
		t.Fatalf("err = %v, want ErrSkipped", err)
	}
	if s := stepOf(e, "a"); s.State != Skipped || s.Wanted != "" {
		t.Fatalf("step = %+v", s)
	}
	// A failure is told as what it is.
	go need()
	q = asked(t, e, "a", "How?", "")
	if err := e.Answer("a", q.ID, "fail"); err != nil {
		t.Fatal(err)
	}
	if err := <-waits; err == nil || !strings.Contains(err.Error(), "it broke") {
		t.Fatalf("err = %v", err)
	}
	// And a yes lets it go on, also through a wrong code.
	go need()
	q = asked(t, e, "a", "How?", "")
	if err := e.Answer("a", q.ID, "page"); err != nil {
		t.Fatal(err)
	}
	q = asked(t, e, "a", "Go there", "")
	if err := e.Answer("a", q.ID, "wrong"); err != nil {
		t.Fatal(err)
	}
	q = asked(t, e, "a", "Go there", "wrong code")
	if err := e.Answer("a", q.ID, "right"); err != nil {
		t.Fatal(err)
	}
	if err := <-waits; err != nil {
		t.Fatalf("err = %v", err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	again := New(t.Context(), dir, []Task{(&world{}).task("a", false)}, nil, nil)
	defer func() { _ = again.Close() }()
	if again.Status().Open {
		t.Fatal("the next daemon forgot that the user has been through it")
	}
}

func TestWhatIsDoneElsewhereIsNoticed(t *testing.T) {
	w := &world{}
	e := New(t.Context(), t.TempDir(), []Task{w.task("a", true)}, nil, nil)
	defer func() { _ = e.Close() }()
	waits := make(chan error, 1)
	go func() { waits <- e.Need(t.Context(), "a", "it has to") }()
	asked(t, e, "a", "How?", "")
	w.done.Store(true)
	e.Check(t.Context())
	if err := <-waits; err != nil {
		t.Fatal(err)
	}
}
