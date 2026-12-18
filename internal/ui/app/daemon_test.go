package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func testScreen(t *testing.T) (*Screens, *Screen) {
	t.Helper()
	run := newFakeRun()
	options := Options{
		Backend: &fakeBackend{run: run},
		Cwd:     "/home/tester/project",
		Home:    "/home/tester",
		Files:   func(context.Context, string) ([]string, error) { return nil, nil },
		Branch:  func(context.Context, string) string { return "main" },
	}
	ctx, cancel := context.WithCancel(context.Background())
	screens := NewScreens(ctx, options, nil)
	t.Cleanup(func() { screens.Close(); cancel(); run.sendClosed() })
	screen, _ := screens.Open(view.Begin{ID: "one"}, preview.Viewer{})
	return screens, screen
}

func TestScreensCountFollowsOpenAndQuit(t *testing.T) {
	screens, first := testScreen(t)
	if got := screens.Count(); got != 1 {
		t.Fatalf("after opening one screen Count() = %d, want 1", got)
	}
	second, leave := screens.Open(view.Begin{ID: "two"}, preview.Viewer{})
	if got := screens.Count(); got != 2 {
		t.Fatalf("after opening a second screen Count() = %d, want 2", got)
	}
	first.Quit()
	if got := screens.Count(); got != 1 {
		t.Fatalf("after quitting one screen Count() = %d, want 1", got)
	}
	leave()
	second.Quit()
	if got := screens.Count(); got != 0 {
		t.Fatalf("after quitting every screen Count() = %d, want 0", got)
	}
}

func TestScreenTakeEventDropsRepeatedSequence(t *testing.T) {
	_, screen := testScreen(t)
	seen := view.NewScreen()
	var seq uint64
	until := func(what string, ok func(*view.Screen) bool) {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			patches, last, wake := screen.Since(seq)
			seq = last
			for _, p := range patches {
				seen.Apply(p)
			}
			if ok(seen) {
				return
			}
			select {
			case <-wake:
			case <-deadline:
				t.Fatalf("timed out waiting for %s; the screen is %+v", what, seen.Slots[view.Log])
			}
		}
	}
	screen.TakeEvent(1, view.Event{Do: "/name", Value: "first"}, true)
	screen.TakeEvent(1, view.Event{Do: "/name", Value: "second"}, true)
	screen.TakeEvent(2, view.Event{Do: "/name", Value: "third"}, true)
	until("the third event", func(s *view.Screen) bool {
		for _, node := range s.Slots[view.Log] {
			if strings.Contains(node.Text, "third") {
				return true
			}
		}
		return false
	})
	var texts []string
	for _, node := range seen.Slots[view.Log] {
		texts = append(texts, node.Text)
	}
	all := strings.Join(texts, "\n")
	if !strings.Contains(all, "first") || strings.Contains(all, "second") {
		t.Errorf("the log has %q, want the first and third events but not the repeated one", all)
	}
}

func TestLastEventLocalFollowsFrontendEvents(t *testing.T) {
	h := newHands(t, nil)
	if !h.lastEventLocal {
		t.Fatal("a new app does not start as local")
	}
	for _, local := range []bool{false, true, false} {
		h.update(frontendEvent{local: local})
		if h.lastEventLocal != local {
			t.Fatalf("after a frontend event with local=%v lastEventLocal = %v", local, h.lastEventLocal)
		}
	}
}

func TestPlainViewEventIsTakenAsLocal(t *testing.T) {
	h := newHands(t, nil)
	h.update(frontendEvent{local: false})
	h.update(view.Event{})
	if !h.lastEventLocal {
		t.Fatal("a plain view event did not reset lastEventLocal to local")
	}
}

type fakeDaemon struct {
	mu         sync.Mutex
	st         DaemonStatus
	statusErr  error
	logs       string
	logsErr    error
	logsN      []int
	restartErr error
	restarts   int
	stopErr    error
	stops      int
}

func (d *fakeDaemon) Status(context.Context) (DaemonStatus, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.st, d.statusErr
}

func (d *fakeDaemon) Restart() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.restarts++
	return d.restartErr
}

func (d *fakeDaemon) Stop() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stops++
	return d.stopErr
}

func (d *fakeDaemon) Logs(lines int) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.logsN = append(d.logsN, lines)
	return d.logs, d.logsErr
}

func (d *fakeDaemon) counts() (restarts, stops int, asked []int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.restarts, d.stops, append([]int(nil), d.logsN...)
}

func newDaemonHands(t *testing.T, d *fakeDaemon) *hands {
	t.Helper()
	old := daemonActionDelay
	daemonActionDelay = 0
	t.Cleanup(func() { daemonActionDelay = old })
	return newHands(t, func(o *Options, _ *fakeBackend, _ *fakeConfig) {
		o.Daemon = d
		o.AgentDir = "/home/tester/.endmin"
	})
}

func TestDaemonCommandWithoutDaemonWarns(t *testing.T) {
	h := newHands(t, nil)
	h.write("/daemon status")
	h.sees("daemon management is unavailable")
}

func TestBareDaemonCommandOpensPicker(t *testing.T) {
	h := newDaemonHands(t, &fakeDaemon{})
	h.write("/daemon")
	var got []string
	for _, option := range h.dialog().Options {
		got = append(got, option.ID)
	}
	if !slices.Equal(got, []string{"status", "logs", "restart", "stop"}) {
		t.Fatalf("picker options = %v, want status, logs, restart, stop", got)
	}
	if strings.Contains(h.screen(), "local only") {
		t.Fatal("a local picker marks stop local only")
	}
}

func TestDaemonPickerRunsTheChosenAction(t *testing.T) {
	h := newDaemonHands(t, &fakeDaemon{logs: "log line"})
	h.write("/daemon")
	h.pick("logs")
	h.sees("Daemon logs (last 40 lines)", "log line")
}

func TestDaemonPickerMarksStopLocalOnlyForRemote(t *testing.T) {
	h := newDaemonHands(t, &fakeDaemon{})
	h.settle(h.update(frontendEvent{event: view.Event{Do: "/daemon"}, local: false}))
	var stopDetail string
	for _, option := range h.dialog().Options {
		if option.ID == "stop" {
			stopDetail = option.Detail
		}
	}
	if !strings.Contains(stopDetail, "local only") {
		t.Fatalf("remote picker stop detail = %q, want a local-only note", stopDetail)
	}
}

func TestDaemonStatusRendersPopulatedFields(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	d := &fakeDaemon{st: DaemonStatus{
		Version: "1.2.3", AgentDir: "/home/tester/.endmin", Socket: "/tmp/endmin.sock",
		StartedAt: now.Add(-2 * time.Minute), Runs: 3, Screens: 2,
		WebURL: "http://127.0.0.1:8787", Tailnet: "up", Service: "installed",
	}}
	h := newDaemonHands(t, d)
	h.now = func() time.Time { return now }
	h.write("/daemon status")
	h.sees("1.2.3", "2m00s", "/home/tester/.endmin", "/tmp/endmin.sock", "Active runs", "3",
		"Open screens", "2", "http://127.0.0.1:8787", "Tailnet", "installed")
}

func TestDaemonStatusOmitsEmptyOptionalFields(t *testing.T) {
	d := &fakeDaemon{st: DaemonStatus{Version: "1.2.3", AgentDir: "/home/tester/.endmin"}}
	h := newDaemonHands(t, d)
	h.write("/daemon status")
	h.sees("Daemon", "1.2.3")
	raw := h.screen()
	for _, label := range []string{"Uptime", "Socket", "Web UI", "Tailnet", "Service"} {
		if strings.Contains(raw, label) {
			t.Errorf("status shows %q although the daemon reported it empty", label)
		}
	}
}

func TestDaemonStatusSurfacesError(t *testing.T) {
	h := newDaemonHands(t, &fakeDaemon{statusErr: errors.New("daemon down")})
	h.write("/daemon status")
	h.sees("daemon down")
}

func TestDaemonLogsDefaultsTo40Lines(t *testing.T) {
	d := &fakeDaemon{logs: "line one\nline two"}
	h := newDaemonHands(t, d)
	h.write("/daemon logs")
	h.sees("Daemon logs (last 40 lines)", "line one", "line two")
	_, _, asked := d.counts()
	if !slices.Equal(asked, []int{40}) {
		t.Fatalf("Logs was asked for %v lines, want 40", asked)
	}
}

func TestDaemonLogsTakesTheGivenCount(t *testing.T) {
	d := &fakeDaemon{logs: "a line"}
	h := newDaemonHands(t, d)
	h.write("/daemon logs 10")
	h.sees("Daemon logs (last 10 lines)")
	_, _, asked := d.counts()
	if !slices.Equal(asked, []int{10}) {
		t.Fatalf("Logs was asked for %v lines, want 10", asked)
	}
}

func TestDaemonLogsClampsCountToMax(t *testing.T) {
	d := &fakeDaemon{logs: "a line"}
	h := newDaemonHands(t, d)
	h.write("/daemon logs 1000")
	h.sees("Daemon logs (last 500 lines)")
	_, _, asked := d.counts()
	if !slices.Equal(asked, []int{500}) {
		t.Fatalf("Logs was asked for %v lines, want 500", asked)
	}
}

func TestDaemonLogsRejectsBadCount(t *testing.T) {
	for _, arg := range []string{"0", "abc", "-5"} {
		d := &fakeDaemon{}
		h := newDaemonHands(t, d)
		h.write("/daemon logs " + arg)
		h.sees("usage: /daemon logs [N]")
		if _, _, asked := d.counts(); len(asked) != 0 {
			t.Fatalf("/daemon logs %s called Logs(%v), want no call", arg, asked)
		}
	}
}

func TestDaemonLogsShowsEmptyNotice(t *testing.T) {
	h := newDaemonHands(t, &fakeDaemon{logs: "  \n"})
	h.write("/daemon logs")
	h.sees("the daemon log is empty")
}

func TestDaemonLogsNamesMissingLogPath(t *testing.T) {
	h := newDaemonHands(t, &fakeDaemon{logsErr: os.ErrNotExist})
	h.write("/daemon logs")
	want := "no daemon log at " + filepath.FromSlash("/home/tester/.endmin/daemon.log")
	if !slices.ContainsFunc(h.scr.Slots[view.Log], func(n view.Node) bool { return n.Text == want }) {
		t.Fatalf("missing notice %q in %+v", want, h.scr.Slots[view.Log])
	}
}

func TestDaemonLogsSurfacesOtherError(t *testing.T) {
	h := newDaemonHands(t, &fakeDaemon{logsErr: errors.New("permission denied")})
	h.write("/daemon logs")
	h.sees("permission denied")
}

func TestDaemonRestartRunsWithoutConfirmation(t *testing.T) {
	d := &fakeDaemon{}
	h := newDaemonHands(t, d)
	h.write("/daemon restart")
	h.sees("restarting daemon")
	if h.dialog().ID != "" {
		t.Fatalf("restart opened dialog %q, want none", h.dialog().ID)
	}
	if restarts, _, _ := d.counts(); restarts != 1 {
		t.Fatalf("Restart called %d times, want 1", restarts)
	}
}

func TestDaemonRestartSurfacesError(t *testing.T) {
	d := &fakeDaemon{restartErr: errors.New("restart refused")}
	h := newDaemonHands(t, d)
	h.write("/daemon restart")
	h.sees("restart refused")
}

func TestDaemonStopFromRemoteIsRefused(t *testing.T) {
	d := &fakeDaemon{}
	h := newDaemonHands(t, d)
	h.settle(h.update(frontendEvent{event: view.Event{Do: "/daemon stop"}, local: false}))
	h.sees("daemon stop is only allowed from a local connection")
	if h.dialog().ID != "" {
		t.Fatalf("remote stop opened dialog %q, want none", h.dialog().ID)
	}
	if _, stops, _ := d.counts(); stops != 0 {
		t.Fatalf("Stop called %d times, want 0", stops)
	}
}

func TestDaemonStopLocalAsksForConfirmation(t *testing.T) {
	d := &fakeDaemon{st: DaemonStatus{Service: "installed"}}
	h := newDaemonHands(t, d)
	h.write("/daemon stop")
	if h.dialog().Label != "Stop the daemon?" {
		t.Fatalf("dialog = %+v, want the stop confirmation", h.dialog())
	}
	if !strings.Contains(h.screen(), "may restart it") {
		t.Fatal("the confirmation does not note that an installed service may restart")
	}
	h.pick("Cancel")
	if _, stops, _ := d.counts(); stops != 0 {
		t.Fatalf("Cancel called Stop %d times, want 0", stops)
	}
}

func TestDaemonStopConfirmStopsAndQuits(t *testing.T) {
	d := &fakeDaemon{}
	h := newDaemonHands(t, d)
	h.write("/daemon stop")
	h.pick("Stop daemon")
	h.sees("stopping daemon")
	if h.effect1(view.Quit).Do == "" {
		t.Fatal("confirming stop did not emit a Quit effect for this screen")
	}
	if _, stops, _ := d.counts(); stops != 1 {
		t.Fatalf("Stop called %d times, want 1", stops)
	}
}

func TestDaemonStopConfirmFromRemoteIsRefused(t *testing.T) {
	d := &fakeDaemon{}
	h := newDaemonHands(t, d)
	h.write("/daemon stop")
	if options := h.dialog().Options; len(options) == 0 || options[0].ID != "stop" {
		t.Fatalf("dialog = %+v, want a stop option first", h.dialog())
	}
	h.settle(h.update(frontendEvent{event: view.Event{Do: h.dialog().Do, Value: "stop"}, local: false}))
	h.sees("daemon stop is only allowed from a local connection")
	if _, stops, _ := d.counts(); stops != 0 {
		t.Fatalf("remote confirmation called Stop %d times, want 0", stops)
	}
}

func TestDaemonStopConfirmSurfacesError(t *testing.T) {
	d := &fakeDaemon{stopErr: errors.New("stop refused")}
	h := newDaemonHands(t, d)
	h.write("/daemon stop")
	h.pick("Stop daemon")
	h.sees("stop refused")
}

func TestDaemonUnknownSubcommandWarns(t *testing.T) {
	for _, arg := range []string{"bogus", "status extra", "logs 5 extra"} {
		d := &fakeDaemon{}
		h := newDaemonHands(t, d)
		h.write("/daemon " + arg)
		h.sees("usage: /daemon [status|restart|stop|logs [N]]")
	}
}
