package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/setup"
)

// farSetup is an engine whose state a frontend knows only as of the last
// change it took, as over a link.
type farSetup struct {
	t      *testing.T
	engine *setup.Engine
	known  setup.Status
	opened []string
}

func (f *farSetup) Status() setup.Status     { return f.known }
func (f *farSetup) Changes() <-chan struct{} { return nil }
func (f *farSetup) must(err error) {
	if err != nil {
		f.t.Error(err)
	}
}
func (f *farSetup) Start(step string) { f.must(f.engine.Start(step)) }
func (f *farSetup) Answer(step, question, value string) {
	f.must(f.engine.Answer(step, question, value))
}
func (f *farSetup) Leave(step string) { f.must(f.engine.Leave(step, false)) }
func (f *farSetup) Skip(step string)  { f.must(f.engine.Leave(step, true)) }
func (f *farSetup) Seen()             { f.must(f.engine.Seen()) }
func (f *farSetup) Opened(_ context.Context, _ string, q setup.Question) {
	f.opened = append(f.opened, q.URL)
}

// until brings the app up to date with the engine until ok.
func (f *farSetup) until(m Model, what string, ok func(Model) bool) Model {
	f.t.Helper()
	for range 500 {
		f.known = f.engine.Status()
		if m = step(f.t, m, setupMovedMsg{}); ok(m) {
			return m
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.t.Fatalf("timed out waiting for %s; the dialog is %q", what, topDialogID(m))
	return m
}

func list(m Model) *Selector {
	sel, _ := m.ui.overlay.Top().(*Selector)
	return sel
}

func newSetupApp(t *testing.T, tasks ...setup.Task) (Model, *farSetup) {
	t.Helper()
	far := &farSetup{t: t, engine: setup.New(t.Context(), t.TempDir(), tasks, nil, nil)}
	t.Cleanup(func() { far.must(far.engine.Close()) })
	m, _, _ := newTestApp(t)
	m.ui.opts.Setup = far
	m.ui.opts.OpenURL = func(context.Context, string) error { return nil }
	far.known = far.engine.Status()
	return m, far
}

func askingTask(done *bool) setup.Task {
	return setup.Task{
		ID: "models", Title: "Models", Required: true, Why: "To think with.",
		Check: func(context.Context) (bool, string) { return *done, "Example" },
		Run: func(_ context.Context, talk *setup.Talk) error {
			if _, err := talk.Choose("From where?", "", []setup.Option{{ID: "a", Label: "Account"}, {ID: "k", Label: "Key"}}); err != nil {
				return err
			}
			_, err := talk.Ask(setup.Question{Kind: setup.Secret, Prompt: "The key", Note: "Kept here."}, func(key string) error {
				if key != "good" {
					return errors.New("not accepted")
				}
				*done = true
				return nil
			})
			return err
		},
	}
}

func TestANewUserIsTakenThroughTheSetup(t *testing.T) {
	var done bool
	m, far := newSetupApp(t, askingTask(&done))
	m = far.until(m, "the steps", func(m Model) bool { return topDialogID(m) == dialogSetup })
	if item, ok := list(m).Selected(); !ok || item.ID != "models" || !strings.Contains(item.Label, "needed") {
		t.Fatalf("the cursor is at %+v, want what is needed", item)
	}
	m = step(t, m, enterKey())
	m = far.until(m, "the choice", func(m Model) bool { return list(m) != nil && list(m).Title() == "From where?" })
	m = step(t, m, enterKey())
	m = far.until(m, "the key", func(m Model) bool { return askTop(m) != nil })
	m = step(t, typeText(t, m, "bad"), enterKey())
	m = far.until(m, "the error", func(m Model) bool { return askTop(m) != nil && strings.Contains(askTop(m).Doc, "not accepted") })
	if strings.Contains(stripped(m.View().Content), "bad") {
		t.Error("the secret shows")
	}
	m = step(t, typeText(t, m, "good"), enterKey())
	m = far.until(m, "the steps again", func(m Model) bool {
		return topDialogID(m) == dialogSetup && list(m).Title() == setupTitle && strings.HasPrefix(list(m).items[0].Label, "✓")
	})
	if item, _ := list(m).Selected(); item.ID != setupDone {
		t.Errorf("the cursor is at %+v, want to start", item)
	}
	m = step(t, m, enterKey())
	if topDialogID(m) != "" || far.engine.Status().Open {
		t.Fatalf("the dialog %q is open, and the setup opens again: %v", topDialogID(m), far.engine.Status().Open)
	}
	m = far.until(m, "nothing", func(m Model) bool { return topDialogID(m) == "" })
	m = runCommandText(t, m, "/setup")
	if topDialogID(m) != dialogSetup {
		t.Fatal("/setup does not bring it back")
	}
}

func TestLeavingAQuestionGoesBackToTheSteps(t *testing.T) {
	var done bool
	m, far := newSetupApp(t, askingTask(&done))
	m = step(t, runCommandText(t, m, "/setup"), enterKey())
	m = far.until(m, "the choice", func(m Model) bool { return list(m) != nil && list(m).Title() == "From where?" })
	m = step(t, m, escKey())
	m = far.until(m, "the steps", func(m Model) bool { return list(m) != nil && list(m).Title() == setupTitle })
	if far.engine.Status().Steps[0].State != setup.Todo {
		t.Fatal("the step still goes on")
	}
	m = step(t, m, escKey())
	if topDialogID(m) != "" {
		t.Fatal("esc does not close the steps")
	}
}

func TestWhatWaitsForTheUserAsksUnprompted(t *testing.T) {
	m, far := newSetupApp(t, setup.Task{
		ID: "github", Title: "GitHub",
		Check: func(context.Context) (bool, string) { return false, "" },
		Run: func(_ context.Context, talk *setup.Talk) error {
			return talk.Page(setup.Question{Prompt: "Sign in", URL: "https://example.com/in", Code: "AB-12"}, func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			}, nil)
		},
	})
	far.must(far.engine.Seen())
	m = typeText(t, m, "half a message")
	waits := make(chan error, 1)
	go func() { waits <- far.engine.Need(t.Context(), "github", "git needs to sign in") }()
	m = far.until(m, "the question", func(m Model) bool { return askTop(m) != nil })
	if doc := askTop(m).Doc; !strings.Contains(doc, "Git needs to sign in") || !strings.Contains(doc, "AB-12") {
		t.Errorf("the question says %q", doc)
	}
	if len(far.opened) != 1 || far.opened[0] != "https://example.com/in" {
		t.Errorf("opened %q", far.opened)
	}
	m = step(t, m, escKey())
	if askTop(m) != nil {
		t.Fatal("the question comes back before the daemon took the answer")
	}
	if err := <-waits; !errors.Is(err, setup.ErrSkipped) {
		t.Fatalf("what waited got %v", err)
	}
	m = far.until(m, "the question to go", func(m Model) bool { return topDialogID(m) == "" })
	if !strings.Contains(stripped(m.View().Content), "half a message") {
		t.Error("what the user was typing is gone")
	}
}

func TestAMessageWithoutAModelLeadsToTheSetupAndIsKept(t *testing.T) {
	var done bool
	m, far := newSetupApp(t, askingTask(&done))
	far.must(far.engine.Seen())
	far.until(m, "the state", func(Model) bool { return !far.known.Open })
	m.ui.models, m.ui.primary = nil, ""
	m = runCommandText(t, m, "build it")
	if topDialogID(m) != dialogSetup {
		t.Fatalf("the dialog is %q", topDialogID(m))
	}
	m = step(t, m, escKey())
	if got := m.ui.ed.value(); got != "build it" {
		t.Fatalf("the editor holds %q", got)
	}
}
