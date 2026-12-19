package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/sessions"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/setup"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// machine is a daemon's core with an agent that does as scripted.
type machine struct {
	core    *core.Core
	store   *settings.Store
	options app.Options
	agent   *testkit.ACPHost
}

func newMachine(t *testing.T, script testkit.Script) *machine {
	t.Helper()
	dir := t.TempDir()
	store, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	agent := testkit.NewACPHost()
	agent.SetScript(script)
	c, err := core.New(core.WithAgentDir(dir), core.WithStarter(agent.Starter()), core.WithSettings(store), core.WithRunStore(),
		core.WithLogger(slog.New(slog.DiscardHandler)), core.WithCancelGrace(500*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return &machine{core: c, store: store, agent: agent, options: app.Options{
		Backend: app.CoreBackend(c), Config: settings.NewConfigService(store, dir, t.TempDir(), nil),
		Sessions: &sessions.Store{Dir: filepath.Join(dir, "sessions")}, Metrics: app.CoreMetrics(c),
		AgentDir: dir, Cwd: testkit.GitRepo(t), Home: "/home/nobody", Model: "antigravity/test", Effort: "medium",
	}}
}

// frontend draws nothing: it only keeps the screen, as every frontend does.
type frontend struct {
	t       *testing.T
	session *app.Session
	*view.Screen
	seq     uint64
	effects []view.Patch
}

func (m *machine) open(t *testing.T, change func(*app.Options)) *frontend {
	t.Helper()
	options := m.options
	if change != nil {
		change(&options)
	}
	session := app.Start(context.Background(), options)
	t.Cleanup(session.Close)
	return &frontend{t: t, session: session, Screen: view.NewScreen()}
}

// until follows the screen until it is ok.
func (f *frontend) until(what string, ok func() bool) {
	f.t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		patches, seq, wake := f.session.Since(f.seq)
		f.seq = seq
		for _, p := range patches {
			f.Apply(p)
			if p.Op == view.Effect {
				f.effects = append(f.effects, p)
			}
		}
		if ok() {
			return
		}
		select {
		case <-wake:
		case <-deadline:
			f.t.Fatalf("timed out waiting for %s; the screen is\n%s", what, f.text())
		}
	}
}

// text is all the words on the screen.
func (f *frontend) text() string {
	raw, err := json.MarshalIndent(f.Slots, "", " ")
	if err != nil {
		f.t.Fatal(err)
	}
	return string(raw)
}

func (f *frontend) shows(words ...string) func() bool {
	return func() bool {
		all := f.text()
		return !slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(all, word) })
	}
}

func (f *frontend) do(do, value string) { f.session.Send(view.Event{Do: do, Value: value}) }

func (f *frontend) dialog() view.Node {
	if nodes := f.Slots[view.Dialog]; len(nodes) > 0 {
		return nodes[0]
	}
	return view.Node{}
}

func (f *frontend) pick(label string) {
	f.t.Helper()
	dialog := f.dialog()
	for _, option := range dialog.Options {
		if strings.Contains(option.Label, label) {
			f.do(dialog.Do, option.ID)
			return
		}
	}
	f.t.Fatalf("no option %q in %+v", label, dialog)
}

func (f *frontend) press(node view.Node, key string) {
	f.t.Helper()
	for _, action := range append(slices.Clone(node.Actions), f.Keys...) {
		if action.Key == key {
			f.do(action.Do, "")
			return
		}
	}
	f.t.Fatalf("nothing is on %s in %+v", key, node)
}

func (f *frontend) last(kind view.Kind) view.Node {
	for _, node := range slices.Backward(f.Slots[view.Log]) {
		if node.Kind == kind {
			return node
		}
	}
	return view.Node{}
}

func TestAMessageIsAnsweredOnTheScreen(t *testing.T) {
	m := newMachine(t, testkit.Script{
		Delay: 2 * time.Millisecond, ThoughtChunks: []string{"Let me ", "see."}, MessageChunks: []string{"The **parser** ", "is ", "fine."},
		ToolCalls: []acp.ToolCall{{ToolCallID: "t1", Title: "read_file", Kind: "read", Status: "completed", RawInput: json.RawMessage(`{"path":"parser.go"}`), RawOutput: json.RawMessage(`"package parser"`)}},
	})
	f := m.open(t, nil)
	f.until("the composer", func() bool { return len(f.Slots[view.Write]) == 1 })
	f.do(view.Send, "Look at the parser")
	f.until("the answer", func() bool { return f.last(view.Markdown).Text == "The **parser** is fine." })
	f.until("the work to end", func() bool { return len(f.Slots[view.Doing]) == 0 })
	if got := f.last(view.Message).Text; got != "Look at the parser" {
		t.Errorf("the message reads %q", got)
	}
	tool := view.Node{}
	for _, node := range f.Slots[view.Log] {
		if node.Label == "read_file" {
			tool = node
		}
	}
	if tool.State != view.Done || tool.Detail != "parser.go" || len(tool.Children) != 1 || tool.Children[0].Text != "package parser" {
		t.Errorf("the tool shows as %+v", tool)
	}
	// Who comes late, or comes back, has the same screen.
	late := &frontend{t: t, session: f.session, Screen: view.NewScreen()}
	late.until("the same screen", func() bool { return true })
	if late.text() != f.text() {
		t.Errorf("a frontend that comes later sees\n%s\nnot\n%s", late.text(), f.text())
	}
	f.do("/copy", "")
	f.until("the clipboard", func() bool {
		return slices.ContainsFunc(f.effects, func(p view.Patch) bool { return p.Do == view.Copy && p.Text == "The **parser** is fine." })
	})
	f.do("/export", "")
	f.until("the file", func() bool {
		return slices.ContainsFunc(f.effects, func(p view.Patch) bool { return p.Do == view.Save && strings.Contains(p.Text, "> Look at the parser") })
	})
}

func TestTwoFrontendsFollowOneRun(t *testing.T) {
	m := newMachine(t, testkit.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"one ", "two ", "three"}})
	first := m.open(t, nil)
	first.do(view.Send, "Count")
	first.until("the run", func() bool { return strings.HasPrefix(first.last(view.Markdown).Text, "one ") })
	second := m.open(t, func(o *app.Options) { o.Continue = true })
	second.until("the same run", second.shows("Count", "one two three"))
	second.do(view.Send, "Again")
	first.until("what the other said", first.shows("Again"))
	first.session.Close()
	second.until("the run to go on alone", func() bool { return len(second.Slots[view.Doing]) == 0 })
	second.do("/name", "Counting")
	second.until("the name", func() bool { return second.Title == "Counting · endmin" })
	third := m.open(t, func(o *app.Options) { o.Resume = true })
	third.until("the list of sessions", func() bool { return third.dialog().Label == "Resume session" })
	third.press(third.dialog(), "esc")
	third.until("the list to close", func() bool { return third.dialog().ID == "" })
}

func TestAnAnswerToAQuestionThatIsGoneIsNotTaken(t *testing.T) {
	m := newMachine(t, testkit.Script{})
	f := m.open(t, nil)
	f.do("/effort", "")
	f.until("the efforts", func() bool { return f.dialog().Label == "Thinking" })
	stale := f.dialog()
	f.pick("high")
	f.until("the choice", func() bool { return f.dialog().ID == "" && f.shows("• high")() })
	f.do("/effort", "")
	f.until("the efforts again", func() bool { return f.dialog().ID != "" })
	if f.dialog().ID == stale.ID {
		t.Fatal("two dialogs have one name")
	}
	if f.dialog().Cursor != "high" {
		t.Errorf("the cursor begins at %q", f.dialog().Cursor)
	}
	f.do(stale.Do, "low")
	f.do("/session", "")
	f.until("the notice", f.shows("not started yet"))
	if f.dialog().ID == "" || f.shows("• low")() {
		t.Fatal("an answer to the old dialog was taken")
	}
	f.press(f.dialog(), "esc")
	f.until("the dialog to close", func() bool { return f.dialog().ID == "" })
}

func TestASettingIsChangedFromTheList(t *testing.T) {
	m := newMachine(t, testkit.Script{})
	f := m.open(t, nil)
	f.do("/settings", "")
	f.until("the settings", func() bool { return len(f.dialog().Options) > 5 })
	f.session.Send(view.Event{Do: f.dialog().Do, Value: "backup.max_mb", Query: "backup"})
	f.until("the question", func() bool { return f.dialog().Kind == view.Field })
	f.do(f.dialog().Do, "lots")
	f.until("what is wrong with it", func() bool { return len(f.dialog().Children) == 1 })
	f.do(f.dialog().Do, "7")
	f.until("the list again", func() bool { return f.dialog().Kind == view.List })
	if d := f.dialog(); d.Value != "backup" || d.Cursor != "backup.max_mb" {
		t.Errorf("the list lost its place: query %q, cursor %q", d.Value, d.Cursor)
	}
	if got, err := m.store.Int("backup.max_mb"); err != nil || got != 7 {
		t.Errorf("backup.max_mb = %d, %v", got, err)
	}
}

func TestFilesComeWithAMessage(t *testing.T) {
	m := newMachine(t, testkit.Script{MessageChunks: []string{"ok"}})
	f := m.open(t, nil)
	f.session.Send(view.Event{Do: view.Send, Value: "Read [File #1: notes.txt]", Files: []view.File{{Name: "notes.txt", Label: "[File #1: notes.txt]", Data: []byte("remember the milk")}}})
	f.until("the answer", func() bool { return f.last(view.Markdown).Text == "ok" })
	f.session.Send(view.Event{Do: view.Send, Value: "and this", Files: []view.File{{Name: "a.bin", Data: []byte{0xff, 0xfe, 0}}}})
	f.until("that it cannot be used", f.shows("a.bin is neither text nor an image"))
}

func TestTheComposerCompletesFiles(t *testing.T) {
	m := newMachine(t, testkit.Script{})
	f := m.open(t, func(o *app.Options) {
		o.Files = func(context.Context, string) ([]string, error) {
			return []string{"cmd/main.go", "internal/parser.go"}, nil
		}
	})
	f.until("a suggestion", func() bool {
		if len(f.Slots[view.Write]) == 0 {
			return false
		}
		f.do(view.Suggest, "pars")
		children := f.Slots[view.Write][0].Children
		return len(children) == 1 && children[0].Value == "pars" && children[0].Options[0].ID == "internal/parser.go"
	})
	if !slices.ContainsFunc(f.Slots[view.Write][0].Options, func(o view.Option) bool { return o.ID == "/model" }) {
		t.Error("the composer does not know the commands")
	}
}

func TestANewUserIsTakenThroughTheSetup(t *testing.T) {
	m := newMachine(t, testkit.Script{})
	var session atomic.Pointer[app.Session]
	done := make(chan struct{})
	engine := setup.New(t.Context(), t.TempDir(), []setup.Task{{
		ID: "models", Title: "Models", Required: true, Why: "To think with.",
		Check: func(context.Context) (bool, string) {
			select {
			case <-done:
				return true, "Example"
			default:
				return false, ""
			}
		},
		Run: func(_ context.Context, talk *setup.Talk) error {
			if _, err := talk.Choose("From where?", "", []setup.Option{{ID: "a", Label: "Account"}}); err != nil {
				return err
			}
			if err := talk.Page(setup.Question{Prompt: "Sign in", URL: "https://example.com/in", Code: "AB-12", Paste: "the code"}, nil, func(code string) error {
				if code != "good" {
					return errors.New("not accepted")
				}
				return nil
			}); err != nil {
				return err
			}
			close(done)
			return nil
		},
	}, {
		ID: "primary", Title: "Choose the main model", Required: true,
		Check: func(context.Context) (bool, string) {
			select {
			case <-done:
				return true, "Example model"
			default:
				return false, ""
			}
		},
	}}, func() {
		if s := session.Load(); s != nil {
			s.Send(app.Moved{})
		}
	}, nil)
	t.Cleanup(func() { _ = engine.Close() })
	f := m.open(t, func(o *app.Options) { o.Setup = engine })
	session.Store(f.session)
	f.session.Send(app.Moved{})
	f.until("the steps", func() bool { return f.dialog().Label == "Getting started" && f.dialog().Cursor == "models" })
	if slices.ContainsFunc(f.dialog().Options, func(o view.Option) bool { return o.ID == "primary" }) {
		t.Error("model selection appeared as a separate step before connecting")
	}
	f.pick("Models (needed)")
	f.until("the choice", func() bool { return f.dialog().Label == "From where?" })
	f.pick("Account")
	f.until("the page", func() bool { return f.dialog().Kind == view.Field })
	if d := f.dialog(); d.URL != "https://example.com/in" || !d.Open || d.Detail != "AB-12" {
		t.Fatalf("the page shows as %+v", d)
	}
	f.do(f.dialog().Do, "bad")
	f.until("the error", f.shows("not accepted"))
	if f.dialog().Open {
		t.Error("the page opens a second time")
	}
	f.do(f.dialog().Do, "good")
	f.until("the step to be done", func() bool {
		return len(f.dialog().Options) > 0 && strings.HasPrefix(f.dialog().Options[0].Label, "✓")
	})
	f.pick("Start using endmin")
	f.until("the setup to close", func() bool { return f.dialog().ID == "" })
}

func TestSetupLinkDialogClosesAutomatically(t *testing.T) {
	m := newMachine(t, testkit.Script{})
	var session atomic.Pointer[app.Session]
	signedIn := make(chan struct{})
	engine := setup.New(t.Context(), t.TempDir(), []setup.Task{{
		ID: "login", Title: "Login", Required: true, Why: "To reach your tailnet.",
		Check: func(context.Context) (bool, string) {
			select {
			case <-signedIn:
				return true, "Signed in"
			default:
				return false, ""
			}
		},
		Run: func(_ context.Context, talk *setup.Talk) error {
			return talk.Page(setup.Question{Prompt: "Sign in to Tailscale", URL: "https://login.tailscale.com/a/abc"}, func(ctx context.Context) error {
				select {
				case <-signedIn:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}, nil)
		},
	}}, func() {
		if s := session.Load(); s != nil {
			s.Send(app.Moved{})
		}
	}, nil)
	t.Cleanup(func() { _ = engine.Close() })
	f := m.open(t, func(o *app.Options) { o.Setup = engine })
	session.Store(f.session)
	f.session.Send(app.Moved{})
	f.until("the steps", func() bool { return f.dialog().Label == "Getting started" && f.dialog().Cursor == "login" })
	f.pick("Login (needed)")
	f.until("the page", func() bool {
		d := f.dialog()
		return d.Kind == view.Field && d.URL == "https://login.tailscale.com/a/abc"
	})
	close(signedIn)
	f.until("the page to close on its own", func() bool { return f.dialog().Kind != view.Field && f.dialog().ID != "" })
	f.until("the notice", f.shows("Login: Signed in"))
	f.until("the steps with the step done", func() bool {
		return f.dialog().Label == "Getting started" && len(f.dialog().Options) > 0 && strings.HasPrefix(f.dialog().Options[0].Label, "✓ Login")
	})
}

func TestTheMetricsAreAPageOfTheScreen(t *testing.T) {
	m := newMachine(t, testkit.Script{MessageChunks: []string{"ok"}})
	f := m.open(t, nil)
	f.do("/metrics", "")
	f.until("the page", func() bool { return len(f.Slots[view.Page]) > 0 })
	f.press(f.Slots[view.Page][0], "tab")
	f.press(f.Slots[view.Page][0], "esc")
	f.until("the page to close", func() bool { return len(f.Slots[view.Page]) == 0 })
}

func TestALongConversationStaysBounded(t *testing.T) {
	screen := view.NewScreen()
	log := app.NewLog(func(p view.Patch) { screen.Apply(p) })
	for i := range 2000 {
		log.PushNotice("info", fmt.Sprint("notice ", i))
	}
	if n := len(screen.Slots[view.Log]); n != 600 {
		t.Fatalf("%d parts are kept", n)
	}
	if last := screen.Slots[view.Log][599].Text; last != "notice 1999" {
		t.Fatalf("the last is %q", last)
	}
}

// modelless fails to start a run until it has a model.
type modelless struct {
	app.Backend
	ready <-chan struct{}
}

func (b modelless) StartRun(ctx context.Context, task core.Task) (app.Runner, error) {
	select {
	case <-b.ready:
		return b.Backend.StartRun(ctx, task)
	default:
		return nil, &core.ErrPrimaryModel{}
	}
}

func TestAMessageBeforeAModelGoesOutOnceOneIsConnected(t *testing.T) {
	m := newMachine(t, testkit.Script{MessageChunks: []string{"hello there"}})
	var session atomic.Pointer[app.Session]
	ready := make(chan struct{})
	engine := setup.New(t.Context(), t.TempDir(), []setup.Task{{
		ID: "models", Title: "Connect an AI model", Required: true,
		Check: func(context.Context) (bool, string) {
			select {
			case <-ready:
				return true, "Example"
			default:
				return false, ""
			}
		},
		Run: func(_ context.Context, talk *setup.Talk) error {
			if _, err := talk.Choose("How should endmin reach an AI model?", "", []setup.Option{{ID: "a", Label: "Account", Doc: "The easy way."}}); err != nil {
				return err
			}
			close(ready)
			return nil
		},
	}}, func() {
		if s := session.Load(); s != nil {
			s.Send(app.Moved{})
		}
	}, nil)
	t.Cleanup(func() { _ = engine.Close() })
	f := m.open(t, func(o *app.Options) {
		o.Setup = engine
		o.Backend = modelless{Backend: o.Backend, ready: ready}
	})
	session.Store(f.session)
	if err := engine.Seen(); err != nil {
		t.Fatal(err)
	}
	f.do(view.Send, "say hello")
	f.until("the step it waits for", func() bool { return f.dialog().Label == "How should endmin reach an AI model?" })
	if f.dialog().Options[0].Doc != "The easy way." {
		t.Errorf("the option is not explained: %+v", f.dialog().Options[0])
	}
	f.until("why it is asked", f.shows("endmin needs an AI model before it can answer"))
	f.pick("Account")
	f.until("the answer", func() bool { return f.last(view.Markdown).Text == "hello there" })
	if strings.Count(f.text(), "say hello") != 1 {
		t.Errorf("what was said shows %d times", strings.Count(f.text(), "say hello"))
	}
}
