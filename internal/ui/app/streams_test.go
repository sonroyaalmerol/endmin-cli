package app

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func testStreamOptions(backend Backend) Options {
	return Options{
		Backend: backend,
		Config:  newFakeConfig(),
		Cwd:     "/home/tester/project",
		Home:    "/home/tester",
		Model:   "test/one",
		Effort:  "medium",
		Files:   func(context.Context, string) ([]string, error) { return nil, nil },
		Branch:  func(context.Context, string) string { return "main" },
	}
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !ok() {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", what)
		case <-tick.C:
		}
	}
}

func TestNewSessionReleasesTheRunStream(t *testing.T) {
	h := newHands(t, nil)
	h.write("go")
	if got := h.run.live.Load(); got != 1 {
		t.Fatalf("after starting a run live subscriptions = %d, want 1", got)
	}
	h.do("/new", "")
	if got := h.run.live.Load(); got != 0 {
		t.Fatalf("after /new live subscriptions = %d, want 0", got)
	}
}

func TestSwitchingToAnotherLiveRunReleasesTheOldStream(t *testing.T) {
	other := newFakeRun()
	other.id = "run-2"
	h := newHands(t, func(_ *Options, b *fakeBackend, _ *fakeConfig) {
		b.runs = map[string]*fakeRun{"run-2": other}
	})
	t.Cleanup(other.sendClosed)
	h.write("go")
	if got := h.run.live.Load(); got != 1 {
		t.Fatalf("after starting run-1 live subscriptions = %d, want 1", got)
	}
	h.settle(h.attachRun("run-2"))
	if got := h.run.live.Load(); got != 0 {
		t.Fatalf("after switching runs, run-1 live subscriptions = %d, want 0", got)
	}
	if got := other.live.Load(); got != 1 {
		t.Fatalf("after switching runs, run-2 live subscriptions = %d, want 1", got)
	}
}

func TestANewRunStartReleasesTheStreamItReplaces(t *testing.T) {
	h := newHands(t, nil)
	h.write("go")
	if got := h.run.live.Load(); got != 1 {
		t.Fatalf("after starting run-1 live subscriptions = %d, want 1", got)
	}
	other := newFakeRun()
	t.Cleanup(other.sendClosed)
	_, sub := other.Attach()
	h.settle(h.step(runStartedMsg{run: other, sub: sub, gen: h.gen}))
	if got := h.run.live.Load(); got != 0 {
		t.Fatalf("after replacing the run, run-1 live subscriptions = %d, want 0", got)
	}
	if got := other.live.Load(); got != 1 {
		t.Fatalf("after replacing the run, run-2 live subscriptions = %d, want 1", got)
	}
}

func TestAStaleRunStartReleasesItsStream(t *testing.T) {
	h := newHands(t, nil)
	_, sub := h.run.Attach()
	if got := h.run.live.Load(); got != 1 {
		t.Fatalf("after attaching live subscriptions = %d, want 1", got)
	}
	h.settle(h.step(runStartedMsg{run: h.run, sub: sub, gen: h.gen - 1}))
	if got := h.run.live.Load(); got != 0 {
		t.Fatalf("after a stale start live subscriptions = %d, want 0", got)
	}
}

func TestSessionCloseReleasesTheRunStream(t *testing.T) {
	run := newFakeRun()
	options := testStreamOptions(&fakeBackend{run: run})
	shown := make(chan string, 1)
	options.Shows = func(id string) {
		select {
		case shown <- id:
		default:
		}
	}
	s := Start(context.Background(), options)
	t.Cleanup(func() { s.Close(); run.sendClosed() })
	s.Send(view.Event{Do: view.Send, Value: "go"})
	waitUntil(t, "the run to be shown", func() bool { return run.live.Load() == 1 })
	select {
	case <-shown:
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for the run to be shown")
	}
	s.Close()
	if got := run.live.Load(); got != 0 {
		t.Fatalf("after Session.Close live subscriptions = %d, want 0", got)
	}
}

type lateStartBackend struct {
	*fakeBackend
	entered chan struct{}
}

func (b *lateStartBackend) StartRun(ctx context.Context, task core.Task) (Runner, error) {
	close(b.entered)
	<-ctx.Done()
	return b.fakeBackend.StartRun(ctx, task)
}

func TestSessionCloseReleasesAStartThatArrivedLate(t *testing.T) {
	run := newFakeRun()
	backend := &lateStartBackend{fakeBackend: &fakeBackend{run: run}, entered: make(chan struct{})}
	s := Start(context.Background(), testStreamOptions(backend))
	t.Cleanup(func() { s.Close(); run.sendClosed() })
	s.Send(view.Event{Do: view.Send, Value: "go"})
	select {
	case <-backend.entered:
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for the run to start")
	}
	s.Close()
	if got := run.live.Load(); got != 0 {
		t.Fatalf("after Session.Close live subscriptions = %d, want 0", got)
	}
}

type releaseStartBackend struct {
	*fakeBackend
	entered chan struct{}
	release chan struct{}
}

func (b *releaseStartBackend) StartRun(ctx context.Context, task core.Task) (Runner, error) {
	close(b.entered)
	<-b.release
	return b.fakeBackend.StartRun(ctx, task)
}

func TestSessionCloseReleasesARunStartQueuedAfterLoopExit(t *testing.T) {
	run := newFakeRun()
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	backend := &releaseStartBackend{fakeBackend: &fakeBackend{run: run}, entered: make(chan struct{}), release: release}
	s := Start(context.Background(), testStreamOptions(backend))
	t.Cleanup(func() { unblock(); s.Close(); run.sendClosed() })
	s.Send(view.Event{Do: view.Send, Value: "go"})
	select {
	case <-backend.entered:
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for the run to start")
	}
	s.Send(bye{})
	select {
	case <-s.over:
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for the session loop to end")
	}
	unblock()
	waitUntil(t, "the late run to attach", func() bool { return run.live.Load() == 1 })
	s.Close()
	if got := run.live.Load(); got != 0 {
		t.Fatalf("after Session.Close live subscriptions = %d, want 0 for a run start queued after loop exit", got)
	}
}

func TestScreenExpireReleasesTheRunStream(t *testing.T) {
	run := newFakeRun()
	ctx, cancel := context.WithCancel(context.Background())
	screens := NewScreens(ctx, testStreamOptions(&fakeBackend{run: run}), nil)
	screens.linger = 0
	t.Cleanup(func() { screens.Close(); cancel(); run.sendClosed() })
	screen, leave := screens.Open(view.Begin{ID: "one"}, preview.Viewer{})
	screen.Send(view.Event{Do: view.Send, Value: "go"})
	waitUntil(t, "the run on the screen", func() bool { return screen.Run() == "run-1" && run.live.Load() == 1 })
	leave()
	waitUntil(t, "the expired screen's stream to be released", func() bool { return run.live.Load() == 0 })
}

func TestScreenQuitReleasesTheRunStream(t *testing.T) {
	run := newFakeRun()
	ctx, cancel := context.WithCancel(context.Background())
	screens := NewScreens(ctx, testStreamOptions(&fakeBackend{run: run}), nil)
	t.Cleanup(func() { screens.Close(); cancel(); run.sendClosed() })
	screen, _ := screens.Open(view.Begin{ID: "one"}, preview.Viewer{})
	screen.Send(view.Event{Do: view.Send, Value: "go"})
	waitUntil(t, "the run on the screen", func() bool { return screen.Run() == "run-1" && run.live.Load() == 1 })
	screen.Quit()
	if got := run.live.Load(); got != 0 {
		t.Fatalf("after Quit live subscriptions = %d, want 0", got)
	}
}
