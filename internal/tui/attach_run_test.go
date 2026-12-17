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
	run      *daemonRun
	mu       sync.Mutex
	attached []string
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
