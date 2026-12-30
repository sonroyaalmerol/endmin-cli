package core

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/lease"
)

// approver answers every select with its first option, as a user who
// approves.
type approver struct {
	mu     sync.Mutex
	host   *Host
	titles []string
}

func (a *approver) sink(event HostEvent) {
	request, ok := event.Data.(uiRequest)
	if event.Type != EventUIRequest || !ok || len(request.Options) == 0 {
		return
	}
	a.mu.Lock()
	a.titles = append(a.titles, request.Title)
	host := a.host
	a.mu.Unlock()
	if err := host.RespondUI(request.RequestID, request.Options[0], true); err != nil {
		panic(err)
	}
}

func (a *approver) asked() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.titles)
}

// approving is a host whose user takes the first option of every question.
func approving(t *testing.T, mutate func(*Options)) (*hostFixture, *approver) {
	t.Helper()
	answers := &approver{}
	f := newFixture(t, func(opts *Options) {
		opts.HasUI, opts.Events = true, answers.sink
		if mutate != nil {
			mutate(opts)
		}
	})
	answers.mu.Lock()
	defer answers.mu.Unlock()
	answers.host = f.host
	return f, answers
}

func leaseFixture(t *testing.T) (*hostFixture, *approver) {
	t.Helper()
	return approving(t, atHome)
}

// fileLease is a lease that is up while its file exists.
func fileLease(t *testing.T) (lease.Spec, string) {
	path := filepath.Join(t.TempDir(), "up")
	return lease.Spec{What: "a test database", Start: "touch " + path, Ready: "test -f " + path, Stop: "rm " + path, Gone: "test ! -f " + path}, path
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (f *hostFixture) leaseItems(kind transcript.Kind) []transcript.Item {
	return slices.DeleteFunc(f.host.stack.log.Items(), func(item transcript.Item) bool { return item.Kind != kind })
}

// Ops starts a database for build, which called it, saying build should
// stop it once its tests pass. Build is told so when it carries on; it
// never does, and the harness stops it as build ends.
func TestALeaseForTheCallerIsToldToItAndEndsWithItsRun(t *testing.T) {
	drivers := fakeWorkflows(t, "build", "ops")
	f, answers := leaseFixture(t)
	must.OK(t, f.host.Input(t.Context(), "/build add an integration test against postgres", DeliverAsFollowUp))
	f.inFront(t, "home>build")
	buildRun := f.host.workflowRun()
	must.OK(t, f.host.callWorkflow(adapter.Call{Workflow: "ops", Why: "the test needs postgres", Brief: adapter.Brief{Task: "start postgres"}}))
	f.inFront(t, "home>build>ops")
	spec, path := fileLease(t)
	spec.StopWhen = "once the integration tests pass"
	l, err := f.host.leases.Start(t.Context(), spec)
	must.OK(t, err)
	if !exists(path) || l.Holder != buildRun || !l.Holds(buildRun) || len(answers.titles) != 1 || !strings.Contains(answers.titles[0], spec.Stop) {
		t.Fatalf("lease %+v, up %v, asked %q", l, exists(path), answers.titles)
	}

	f.host.workflowFinished(adapter.Finished{Outcome: adapter.OutcomeDone, Report: "postgres is up"})
	f.inFront(t, "home>build")
	if !exists(path) {
		t.Fatal("the lease ended with the run that started it, not the one it is for")
	}
	var returns []adapter.Return
	testkit.WaitFor(t, 5*time.Second, func() bool { _, _, returns, _ = drivers["build"].record(); return len(returns) > 0 }, "build carrying on")
	if text := returns[0].Text(); !strings.Contains(text, "lease_stop once the integration tests pass") || !strings.Contains(text, "run "+buildRun+" ends") {
		t.Fatalf("build is not told how and when to stop it:\n%s", text)
	}

	f.host.workflowFinished(adapter.Finished{Outcome: adapter.OutcomeDone, Report: "The test passes."})
	f.inFront(t, "home")
	testkit.WaitFor(t, 5*time.Second, func() bool { return !exists(path) && len(f.leaseItems(transcript.LeaseEnded)) == 1 }, "the lease stopped")
	if ended := f.leaseItems(transcript.LeaseEnded)[0]; ended.Outcome != "stopped" || !strings.Contains(ended.Text, buildRun) {
		t.Fatalf("ended = %+v", ended)
	}
}

// The session holding a lease stops it once it is done with it.
func TestTheHolderStopsALease(t *testing.T) {
	f, _ := leaseFixture(t)
	spec, path := fileLease(t)
	l, err := f.host.leases.Start(t.Context(), spec)
	must.OK(t, err)
	if l.Until[0].Kind != lease.ConversationCloses {
		t.Fatalf("home's lease ends %v", l.Until)
	}
	if _, err := f.host.leases.Stop(t.Context(), l.ID); err != nil || exists(path) {
		t.Fatalf("stop: %v, up %v", err, exists(path))
	}
	if _, err := f.host.leases.Stop(t.Context(), l.ID); err == nil {
		t.Fatal("a lease stopped twice")
	}
}

// A stop that fails is recorded, and the user and home are told how to
// stop it by hand; /leases stop runs it for the user.
func TestAStopThatFailsIsToldToHome(t *testing.T) {
	f, _ := leaseFixture(t)
	spec, _ := fileLease(t)
	spec.Stop, spec.Gone = "echo 'cannot reach the cluster'; exit 3", ""
	l, err := f.host.leases.Start(t.Context(), spec)
	must.OK(t, err)
	must.OK(t, f.host.Input(t.Context(), "/leases stop "+l.ID, DeliverAsFollowUp))
	testkit.WaitFor(t, 5*time.Second, func() bool { return len(f.leaseItems(transcript.LeaseEnded)) == 1 }, "the stop")
	if ended := f.leaseItems(transcript.LeaseEnded)[0]; ended.Outcome != transcript.LeaseLeft || !strings.Contains(ended.Text, "cannot reach the cluster") {
		t.Fatalf("ended = %+v", ended)
	}
	if notes := f.host.takeNotes(); !strings.Contains(notes, l.ID) || !strings.Contains(notes, spec.Stop) || !strings.Contains(notes, "cannot reach the cluster") {
		t.Fatalf("home is not told: %q", notes)
	}
}

// A start that fails runs the stop, and keeps nothing.
func TestAStartThatFailsKeepsNothing(t *testing.T) {
	f, _ := leaseFixture(t)
	spec, path := fileLease(t)
	spec.Ready = "false"
	f.host.leases.ReadyWait = 100 * time.Millisecond
	if _, err := f.host.leases.Start(t.Context(), spec); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("start = %v", err)
	}
	if ended := f.leaseItems(transcript.LeaseEnded); len(ended) != 1 || ended[0].Outcome != "stopped" {
		t.Fatalf("ended = %+v", ended)
	}
	if exists(path) || len(f.host.leases.Held()) != 0 {
		t.Fatalf("up %v, held %v", exists(path), f.host.leases.Held())
	}
}

// After a restart the transcript has the leases again; what ended them
// while the daemon was down ends them as it runs.
func TestLeasesComeBackAndWhatEndedThemMeanwhileEndsThem(t *testing.T) {
	f, _ := leaseFixture(t)
	ranOut, overRun := fileLease(t)
	kept, keptPath := fileLease(t)
	for _, path := range []string{overRun, keptPath} {
		must.OK(t, os.WriteFile(path, nil, 0o600))
	}
	ranOut.Until = []lease.Condition{{Kind: lease.RunEnds, Run: "build-1"}}
	kept.Until = []lease.Condition{{Kind: lease.After, Minutes: 60}}
	old := time.Now().Add(-30 * time.Minute)
	items := []transcript.Item{
		{Kind: transcript.LeaseStarted, Lease: &lease.Lease{ID: "lease-1", Spec: ranOut.Resolve("", "", false), Started: old}},
		{Kind: transcript.LeaseStarted, Lease: &lease.Lease{ID: "lease-2", Spec: kept.Resolve("", "", false), Started: old}},
		{Kind: transcript.Ended, Workflow: "build", RunID: "build-1", Outcome: "done"},
	}
	for _, item := range items {
		f.host.stack.log.Add(item)
	}
	f.host.leases.Restore(f.host.stack.log.Items())
	f.host.leases.Settle(t.Context(), f.host.homeInFront())
	testkit.WaitFor(t, 5*time.Second, func() bool { return !exists(overRun) }, "the lease of the ended run stopped")
	if !exists(keptPath) || len(f.host.leases.Held()) != 1 || f.host.leases.Held()[0].ID != "lease-2" {
		t.Fatalf("held = %+v", f.host.leases.Held())
	}
	f.host.EndLeases(t.Context())
	if exists(keptPath) || len(f.host.leases.Held()) != 0 {
		t.Fatal("closing the conversation left a lease up")
	}
}

// A conversation that comes back holds its leases again: one whose holder
// ended meanwhile stops, and the run in front is told of the one it holds.
func TestARestoredConversationHoldsItsLeases(t *testing.T) {
	drivers := fakeWorkflows(t, "build", "ops")
	ended, endedPath := fileLease(t)
	held, heldPath := fileLease(t)
	for _, path := range []string{endedPath, heldPath} {
		must.OK(t, os.WriteFile(path, nil, 0o600))
	}
	held.StopWhen = "once the tests pass"
	items := []transcript.Item{
		{Kind: transcript.Started, Workflow: "build", RunID: "build-1", Text: "add the test"},
		{Kind: transcript.Started, Workflow: "ops", RunID: "ops-1", By: "build-1", Text: "start postgres"},
		{Kind: transcript.LeaseStarted, Lease: &lease.Lease{ID: "lease-1", Spec: ended.Resolve("ops-1", "build-1", false), Workflow: "ops", Run: "ops-1", Holder: "ops-1", Started: time.Now()}},
		{Kind: transcript.LeaseStarted, Lease: &lease.Lease{ID: "lease-2", Spec: held.Resolve("ops-1", "build-1", true), Workflow: "ops", Run: "ops-1", Holder: "build-1", Started: time.Now()}},
		{Kind: transcript.Ended, Workflow: "ops", RunID: "ops-1", By: "build-1", Outcome: "done", Text: "up"},
	}
	f := newFixture(t, func(opts *Options) {
		atHome(opts)
		opts.Resume = &HostResume{transcript: items}
	})
	must.OK(t, f.host.Resume())
	testkit.WaitFor(t, 5*time.Second, func() bool {
		_, _, returns, _ := drivers["build"].record()
		return len(returns) == 1 && !exists(endedPath)
	}, "build to carry on and the ended run's lease to stop")
	_, _, returns, _ := drivers["build"].record()
	if !exists(heldPath) || !strings.Contains(returns[0].Text(), "lease-2") || !strings.Contains(returns[0].Text(), "once the tests pass") {
		t.Fatalf("held up %v; return:\n%s", exists(heldPath), returns[0].Text())
	}
	if activity := f.host.Activity(); activity.Leases != 1 || len(activity.Stack) != 2 {
		t.Fatalf("activity = %+v", activity)
	}
}

func TestExpiredLeaseStopsOnceOnRestore(t *testing.T) {
	spec, path := fileLease(t)
	must.OK(t, os.WriteFile(path, nil, 0600))
	spec.Until = []lease.Condition{{Kind: lease.After, Minutes: 1}}
	l := lease.Lease{ID: "lease-7", Spec: spec, Started: time.Now().Add(-time.Hour)}
	f := newFixture(t, func(opts *Options) {
		atHome(opts)
		opts.Resume = &HostResume{transcript: []transcript.Item{{Kind: transcript.LeaseStarted, Lease: &l}}}
	})
	must.OK(t, f.host.Resume())
	testkit.WaitFor(t, 5*time.Second, func() bool { return len(f.leaseItems(transcript.LeaseEnded)) > 0 }, "expired lease")
	if exists(path) || len(f.leaseItems(transcript.LeaseEnded)) != 1 {
		t.Fatal("expected one successful stop")
	}
	if id := f.host.leases.NextID(); id != "lease-8" {
		t.Fatal(id)
	}
}

func TestCancelledStopStillCleansUpWorkspaceLease(t *testing.T) {
	f, _ := leaseFixture(t)
	spec, _ := fileLease(t)
	spec.Start, spec.Stop, spec.Ready, spec.Gone = "touch up", "rm up", "test -f up", "test ! -f up"
	l, err := f.host.leases.Start(t.Context(), spec)
	must.OK(t, err)
	path := filepath.Join(f.host.Cwd(), "up")
	if !exists(path) {
		t.Fatal("start ran outside workspace")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.host.leases.Stop(ctx, l.ID); err != nil || exists(path) {
		t.Fatalf("stop: %v", err)
	}
}

func TestCloseCancelsLeaseWaitingForReadiness(t *testing.T) {
	f, _ := leaseFixture(t)
	spec, path := fileLease(t)
	spec.Ready = "false"
	done := make(chan error, 1)
	go func() { _, err := f.host.leases.Start(t.Context(), spec); done <- err }()
	testkit.WaitFor(t, 5*time.Second, func() bool { return exists(path) }, "lease start")
	f.host.EndLeases(t.Context())
	if err := <-done; err == nil || exists(path) || len(f.leaseItems(transcript.LeaseEnded)) != 1 {
		t.Fatalf("start error %v, left up %v", err, exists(path))
	}
}

func TestLeaseNeedsAnActiveRun(t *testing.T) {
	f, _ := leaseFixture(t)
	spec, path := fileLease(t)
	spec.Until = []lease.Condition{{Kind: lease.RunEnds, Run: "gone"}}
	if _, err := f.host.leases.Start(t.Context(), spec); err == nil || exists(path) {
		t.Fatalf("start error %v, up %v", err, exists(path))
	}
}
