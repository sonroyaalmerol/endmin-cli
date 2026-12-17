package tui

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

// daemonRun is a run that goes on in a daemon after the terminal leaves.
type daemonRun struct {
	*fakeRun
	mu       sync.Mutex
	detached int
	title    string
}

func (r *daemonRun) Rename(title string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.title = title
}

func (r *daemonRun) Detach() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.detached++
}

func (r *daemonRun) detaches() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.detached
}

// daemonBackend is a backend whose runs outlive the terminal.
type daemonBackend struct {
	*fakeBackend
	live     []core.State
	stored   []core.StoredRun
	run      *daemonRun
	mu       sync.Mutex
	attached []string
	restored []string
}

func (b *daemonBackend) Stored(cwd string, all bool) []core.StoredRun {
	var out []core.StoredRun
	for _, run := range b.stored {
		if all || run.Info.Cwd == cwd {
			out = append(out, run)
		}
	}
	return out
}

func (b *daemonBackend) Restore(_ context.Context, runID string) (Runner, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.restored = append(b.restored, runID)
	return b.run, nil
}

func (b *daemonBackend) StartRun(ctx context.Context, task core.Task) (Runner, error) {
	if _, err := b.fakeBackend.StartRun(ctx, task); err != nil {
		return nil, err
	}
	return b.run, nil
}

func (b *daemonBackend) Live() []core.State { return b.live }

func (b *daemonBackend) Attach(_ context.Context, runID string) (Runner, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.attached = append(b.attached, runID)
	return b.run, nil
}

func newDaemonApp(t *testing.T, opts Options, live ...core.State) (Model, *daemonBackend) {
	t.Helper()
	run := &daemonRun{fakeRun: newFakeRun()}
	backend := &daemonBackend{fakeBackend: &fakeBackend{run: run.fakeRun, models: []core.Model{{ID: "test/one"}}}, live: live, run: run}
	opts.Backend = backend
	if opts.Cwd == "" {
		opts.Cwd = "/home/tester/project"
	}
	opts.Home = "/home/tester"
	opts.Model = "test/one"
	opts.Files = func(context.Context, string) ([]string, error) { return nil, nil }
	opts.Branch = func(context.Context, string) string { return "" }
	opts.IsDir = func(string) bool { return true }
	return New(t.Context(), opts), backend
}

func TestQuittingLeavesADaemonRunGoing(t *testing.T) {
	m, backend := newDaemonApp(t, Options{})
	m = startTestRun(t, m)
	m = step(t, m, ctrlKey('c'))
	m = step(t, m, ctrlKey('c'))
	if !m.quitting {
		t.Fatal("the second ctrl+c should quit")
	}
	if got := backend.run.detaches(); got != 1 {
		t.Fatalf("detaches = %d, want 1", got)
	}
	if backend.run.closeCalls != 0 {
		t.Fatal("quitting closed a run that goes on in the daemon")
	}
}

func TestContinueAttachesToTheRunGoingOnInTheFolder(t *testing.T) {
	cwd := "/home/tester/project"
	older := core.State{RunID: "old", Status: core.StatusIdle, Info: core.RunInfo{Text: "old task", Cwd: cwd, Started: time.Now().Add(-time.Hour)}}
	newer := core.State{RunID: "new", Status: core.StatusRunning, Info: core.RunInfo{Text: "Ship the parser rewrite", Cwd: cwd, Started: time.Now()}}
	elsewhere := core.State{RunID: "far", Status: core.StatusRunning, Info: core.RunInfo{Text: "elsewhere", Cwd: "/tmp", Started: time.Now()}}
	m, backend := newDaemonApp(t, Options{Cwd: cwd, Continue: true, Sessions: LocalSessions(&settings.SessionStore{Dir: t.TempDir()})}, older, newer, elsewhere)
	m = drain(t, m, m.initialResume())
	if len(backend.attached) != 1 || backend.attached[0] != "new" {
		t.Fatalf("attached = %v, want the newest run in the folder", backend.attached)
	}
	if m.run == nil {
		t.Fatal("the terminal does not follow the run it attached to")
	}
	if text := stripped(m.ui.tr.RenderAll(m.width)); !strings.Contains(text, "Ship the parser rewrite") {
		t.Fatalf("transcript = %q, want the run's first message", text)
	}
}

func TestResumeListsTheRunsGoingOn(t *testing.T) {
	live := core.State{RunID: "r1", Status: core.StatusRunning, Activity: core.Activity{Busy: true, WaitingForUser: true},
		Info: core.RunInfo{Text: "Ship the parser rewrite", Cwd: "/home/tester/project", Started: time.Now()}}
	m, _ := newDaemonApp(t, Options{Sessions: LocalSessions(&settings.SessionStore{Dir: t.TempDir()})}, live)
	m.openResumeSelector(false)
	sel := m.topSelector()
	if sel == nil {
		t.Fatal("no resume selector")
	}
	item, ok := sel.Selected()
	if !ok || item.ID != liveRunPrefix+"r1" || !strings.Contains(item.Label, "waiting for you") {
		t.Fatalf("first item = %+v, want the run waiting for the user", item)
	}
}

func TestContinueRestoresTheSavedRunOfTheFolder(t *testing.T) {
	cwd := "/home/tester/project"
	m, backend := newDaemonApp(t, Options{Cwd: cwd, Continue: true, Sessions: LocalSessions(&settings.SessionStore{Dir: t.TempDir()})})
	backend.stored = []core.StoredRun{{ID: "kept", Title: "parser", Info: core.RunInfo{Text: "Ship the parser rewrite", Cwd: cwd}, Updated: time.Now()}}
	m = drain(t, m, m.initialResume())
	if len(backend.restored) != 1 || backend.restored[0] != "kept" {
		t.Fatalf("restored = %v, want the saved run of the folder", backend.restored)
	}
	if m.run == nil || m.sessionName != "parser" {
		t.Fatalf("run = %v, name = %q", m.run, m.sessionName)
	}
}

func TestADaemonKeepsTheSessionNotTheTerminal(t *testing.T) {
	dir := t.TempDir()
	m, backend := newDaemonApp(t, Options{Sessions: LocalSessions(&settings.SessionStore{Dir: dir})})
	m = startTestRun(t, m)
	if m.journal != nil {
		t.Fatal("the terminal opened a journal of its own for a run the daemon keeps")
	}
	m = runCommandText(t, m, "/name parser")
	backend.run.mu.Lock()
	title := backend.run.title
	backend.run.mu.Unlock()
	if title != "parser" {
		t.Fatalf("run title = %q, want parser", title)
	}
}

func runCommandText(t *testing.T, m Model, text string) Model {
	t.Helper()
	m.ed.setValue(text)
	return step(t, m, enterKey())
}

func TestResumeListsSavedRunsAfterTheOnesGoingOn(t *testing.T) {
	live := core.State{RunID: "r1", Status: core.StatusRunning, Info: core.RunInfo{Text: "going", Cwd: "/home/tester/project", Started: time.Now()}}
	m, backend := newDaemonApp(t, Options{Sessions: LocalSessions(&settings.SessionStore{Dir: t.TempDir()})}, live)
	backend.stored = []core.StoredRun{{ID: "kept", Info: core.RunInfo{Text: "saved one", Cwd: "/home/tester/project"}, Updated: time.Now()}}
	m.openResumeSelector(false)
	sel := m.topSelector()
	if sel == nil {
		t.Fatal("no resume selector")
	}
	items := sel.items
	if len(items) < 2 || items[0].ID != liveRunPrefix+"r1" || items[1].ID != storedRunPrefix+"kept" {
		t.Fatalf("items = %+v, want the run going on, then the saved one", items)
	}
}
