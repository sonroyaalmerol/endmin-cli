package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func newTestQueue() *runQueue {
	return &runQueue{wake: make(chan struct{}, 1)}
}

func drainQueue(q *runQueue) []string {
	var got []string
	for {
		item, ok := q.next()
		if !ok {
			return got
		}
		got = append(got, item.text)
	}
}

func TestQueuePushFIFOForSteers(t *testing.T) {
	q := newTestQueue()
	q.push(queueItem{text: "steer-1", steer: true, user: true})
	q.push(queueItem{text: "steer-2", steer: true, user: true})
	q.push(queueItem{text: "steer-3", steer: true, user: true})
	got := drainQueue(q)
	want := []string{"steer-1", "steer-2", "steer-3"}
	if !slices.Equal(got, want) {
		t.Fatalf("popped = %q, want %q", got, want)
	}
}

func TestQueuePushClassPriority(t *testing.T) {
	q := newTestQueue()
	q.push(queueItem{text: "follow-1", user: true, followUp: true})
	q.push(queueItem{text: "steer-1", steer: true, user: true})
	q.push(queueItem{text: "governance", governance: true})
	q.push(queueItem{text: "engine-steer", steer: true})
	q.push(queueItem{text: "follow-2", user: true, followUp: true})
	q.push(queueItem{text: "steer-2", steer: true, user: true})
	got := drainQueue(q)
	want := []string{"governance", "steer-1", "engine-steer", "steer-2", "follow-1", "follow-2"}
	if !slices.Equal(got, want) {
		t.Fatalf("popped = %q, want %q", got, want)
	}
}

func TestParseDeliveryMode(t *testing.T) {
	mode, err := ParseDeliveryMode("")
	if err != nil || mode != DeliveryOneAtATime {
		t.Fatalf("empty mode = %q, %v", mode, err)
	}
	mode, err = ParseDeliveryMode("all")
	if err != nil || mode != DeliveryAll {
		t.Fatalf("all mode = %q, %v", mode, err)
	}
	if _, err := ParseDeliveryMode("bogus"); !errors.Is(err, ErrDeliveryMode) {
		t.Fatalf("bogus mode error = %v, want ErrDeliveryMode", err)
	}
}

func TestQueueNextMergesInAllMode(t *testing.T) {
	q := newTestQueue()
	q.setModes(DeliveryAll, DeliveryAll)
	q.push(queueItem{text: "first", user: true, followUp: true})
	q.push(queueItem{text: "second", user: true, followUp: true})
	q.push(queueItem{text: "third", user: true, followUp: true})
	item, ok := q.next()
	if !ok || item.text != "first\n\nsecond\n\nthird" {
		t.Fatalf("merged item = %q, %v", item.text, ok)
	}
	if _, ok := q.next(); ok {
		t.Fatal("all-mode merge left extra items behind")
	}
}

func TestQueueNextOneAtATime(t *testing.T) {
	q := newTestQueue()
	q.push(queueItem{text: "first", user: true, followUp: true})
	q.push(queueItem{text: "second", user: true, followUp: true})
	first, ok := q.next()
	if !ok || first.text != "first" {
		t.Fatalf("first item = %q, %v", first.text, ok)
	}
	second, ok := q.next()
	if !ok || second.text != "second" {
		t.Fatalf("second item = %q, %v", second.text, ok)
	}
}

func TestQueueNextDoesNotMergeCommands(t *testing.T) {
	q := newTestQueue()
	q.setModes(DeliveryAll, DeliveryAll)
	q.push(queueItem{text: "first", user: true, followUp: true})
	q.push(queueItem{text: "/workflow-next", user: true, followUp: true})
	item, ok := q.next()
	if !ok || item.text != "first" {
		t.Fatalf("first item = %q, %v", item.text, ok)
	}
	next, ok := q.next()
	if !ok || next.text != "/workflow-next" {
		t.Fatalf("command item = %q, %v", next.text, ok)
	}
}

func TestQueueClearUserKeepsGovernanceAndCommands(t *testing.T) {
	q := newTestQueue()
	q.push(queueItem{text: "steer", steer: true, user: true})
	q.push(queueItem{text: "governance", governance: true})
	q.push(queueItem{command: endmin.CmdWorkflowNext})
	q.push(queueItem{text: "follow", user: true, followUp: true})
	cleared := q.clearUser()
	if !slices.Equal(cleared.Steering, []string{"steer"}) || !slices.Equal(cleared.FollowUp, []string{"follow"}) {
		t.Fatalf("cleared queue = %+v", cleared)
	}
	if q.pending() != 2 {
		t.Fatalf("pending = %d, want 2", q.pending())
	}
	governance, ok := q.next()
	if !ok || !governance.governance {
		t.Fatalf("first remaining = %+v, %v", governance, ok)
	}
	command, ok := q.next()
	if !ok || command.command != endmin.CmdWorkflowNext {
		t.Fatalf("second remaining = %+v, %v", command, ok)
	}
	if _, ok := q.next(); ok {
		t.Fatal("clearUser dropped non-user items unexpectedly")
	}
	data, err := json.Marshal(cleared)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"steering":["steer"],"followUp":["follow"]}` {
		t.Fatalf("cleared json = %s", data)
	}
	empty := q.clearUser()
	data, err = json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"steering":[],"followUp":[]}` {
		t.Fatalf("empty cleared json = %s", data)
	}
}

func TestQueueAbortRestoresClaimedItem(t *testing.T) {
	q := newTestQueue()
	q.push(queueItem{text: "claimed follow", user: true, followUp: true})
	item, ok := q.next()
	if !ok || item.text != "claimed follow" {
		t.Fatalf("claimed item = %q, %v", item.text, ok)
	}
	session, prompting, removed := q.abort()
	if session != nil || prompting {
		t.Fatalf("abort state = %v, %v", session, prompting)
	}
	if len(removed) != 1 || removed[0].text != "claimed follow" {
		t.Fatalf("removed = %+v", removed)
	}
	if !q.takeAborted() {
		t.Fatal("abort after claim did not set the aborted flag")
	}
	cleared := q.clearUser()
	if len(cleared.Steering) != 0 || len(cleared.FollowUp) != 0 {
		t.Fatalf("queue after abort = %+v, want empty", cleared)
	}
}

func TestQueueReleaseClearsStaleClaimAndAbort(t *testing.T) {
	q := newTestQueue()
	q.push(queueItem{text: "claimed follow", user: true, followUp: true})
	if _, ok := q.next(); !ok {
		t.Fatal("next did not pop the queued item")
	}
	q.abort()
	if !q.takeAborted() {
		t.Fatal("abort did not set the aborted flag")
	}
	q.release()
	q.push(queueItem{text: "next prompt", user: true})
	if _, ok := q.next(); !ok {
		t.Fatal("next did not pop the next prompt")
	}
	if q.takeAborted() {
		t.Fatal("release left the aborted flag set")
	}
	q.release()
	if _, prompting, removed := q.abort(); prompting || len(removed) != 0 {
		t.Fatalf("abort after release = %v, %+v", prompting, removed)
	}
}

func stopDriver(t *testing.T, host *Host) {
	t.Helper()
	host.driverCancel()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-host.driverDone:
	case <-timer.C:
		t.Fatal("driver did not stop")
	}
}

func TestHostAbortRestoresClaimedAndSkipsPrompt(t *testing.T) {
	var log eventLog
	f := newFixture(t, func(opts *Options) { opts.Events = log.sink })
	host := f.host
	stopDriver(t, host)
	host.queue.mu.Lock()
	host.queue.items = append(host.queue.items, queueItem{text: "queued follow", user: true, followUp: true})
	host.queue.mu.Unlock()
	claimed, ok := host.queue.next()
	if !ok || claimed.text != "queued follow" {
		t.Fatalf("claimed = %+v, %v", claimed, ok)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := host.Abort(ctx); err != nil {
		t.Fatal(err)
	}
	restored, ok := log.first(EventQueueRestored)
	if !ok {
		t.Fatal("abort did not emit queue_restored")
	}
	queue, ok := restored.Data.(Queue)
	if !ok || !slices.Equal(queue.FollowUp, []string{"queued follow"}) {
		t.Fatalf("restored data = %+v", restored.Data)
	}
	if log.count(EventQueueUpdate) == 0 {
		t.Fatal("abort did not emit queue_update")
	}
	before := len(f.fake.Prompts())
	if err := host.turn(ctx, claimed.text); err != nil {
		t.Fatal(err)
	}
	if got := len(f.fake.Prompts()); got != before {
		t.Fatalf("prompts = %d, want %d", got, before)
	}
}

func TestHostAbortIdleAfterCommandReleaseDoesNotSkipPrompt(t *testing.T) {
	var log eventLog
	f := newFixture(t, func(opts *Options) { opts.Events = log.sink })
	host := f.host
	host.sendInput("/workflow-next", endmin.SendOpts{}, true)
	testkit.WaitFor(t, 5*time.Second, func() bool {
		host.queue.mu.Lock()
		defer host.queue.mu.Unlock()
		return len(host.queue.items) == 0 && host.queue.claimed == nil && !host.queue.prompting
	}, "the command run to settle")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := host.Abort(ctx); err != nil {
		t.Fatal(err)
	}
	if log.count(EventQueueRestored) != 0 {
		t.Fatal("idle abort restored an already finished command")
	}
	before := len(f.fake.Prompts())
	host.sendInput("hello", endmin.SendOpts{}, true)
	testkit.WaitFor(t, 5*time.Second, func() bool {
		return len(f.fake.Prompts()) > before
	}, "the prompt after an idle abort")
}

func TestHostTakeSteeringRequiresActiveSession(t *testing.T) {
	var log eventLog
	f := newFixture(t, func(opts *Options) { opts.Events = log.sink })
	host := f.host
	stopDriver(t, host)
	host.queue.mu.Lock()
	host.queue.items = append(host.queue.items, queueItem{text: "steer", steer: true, user: true})
	host.queue.mu.Unlock()
	if got := host.takeSteering("other"); len(got) != 0 {
		t.Fatalf("takeSteering not prompting = %q", got)
	}
	session, err := host.sess.currentSession()
	if err != nil {
		t.Fatal(err)
	}
	host.queue.beginPrompt(session)
	defer host.queue.endPrompt()
	if got := host.takeSteering("other"); len(got) != 0 {
		t.Fatalf("takeSteering wrong session = %q", got)
	}
	got := host.takeSteering(session.ID())
	if !slices.Equal(got, []string{"steer"}) {
		t.Fatalf("takeSteering = %q, want [steer]", got)
	}
	if log.count(EventUserMessage) == 0 {
		t.Fatal("takeSteering did not emit user_message")
	}
	if log.count(EventQueueUpdate) == 0 {
		t.Fatal("takeSteering did not emit queue_update")
	}
	if mid := host.queue.midTurnTexts(); !slices.Equal(mid, []string{"steer"}) {
		t.Fatalf("midTurnTexts = %q", mid)
	}
}

func TestHostQueueStateAndClear(t *testing.T) {
	var log eventLog
	f := newFixture(t, func(opts *Options) {
		opts.Events = log.sink
		opts.SteeringMode = string(DeliveryAll)
	})
	host := f.host
	stopDriver(t, host)
	state := host.State()
	if state.SteeringMode != string(DeliveryAll) || state.FollowUpMode != string(DeliveryOneAtATime) {
		t.Fatalf("state modes = %q, %q", state.SteeringMode, state.FollowUpMode)
	}
	if err := host.SetSteeringMode("bogus"); !errors.Is(err, ErrDeliveryMode) {
		t.Fatalf("bogus steering mode error = %v", err)
	}
	if err := host.SetFollowUpMode(string(DeliveryAll)); err != nil {
		t.Fatal(err)
	}
	host.queue.mu.Lock()
	host.queue.items = append(host.queue.items,
		queueItem{text: "steer", steer: true, user: true},
		queueItem{text: "follow", user: true, followUp: true},
	)
	host.queue.mu.Unlock()
	queue := host.Queue()
	if !slices.Equal(queue.Steering, []string{"steer"}) || !slices.Equal(queue.FollowUp, []string{"follow"}) {
		t.Fatalf("queue = %+v", queue)
	}
	cleared := host.ClearQueue()
	if !slices.Equal(cleared.Steering, []string{"steer"}) || !slices.Equal(cleared.FollowUp, []string{"follow"}) {
		t.Fatalf("cleared = %+v", cleared)
	}
	if log.count(EventQueueUpdate) == 0 {
		t.Fatal("clear did not emit queue_update")
	}
	state = host.State()
	if len(state.Pending.Steering) != 0 || len(state.Pending.FollowUp) != 0 {
		t.Fatalf("pending after clear = %+v", state.Pending)
	}
}

func TestNewRejectsInvalidDeliveryMode(t *testing.T) {
	fakeHost := testkit.NewACPHost()
	rt, err := agent.New(t.Context(), agent.Options{Starter: fakeHost.Starter(), FileSystem: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rt.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	_, err = New(t.Context(), rt, Options{AgentDir: t.TempDir(), Cwd: testkit.GitRepo(t), SteeringMode: "bogus"})
	if !errors.Is(err, ErrDeliveryMode) {
		t.Fatalf("New error = %v, want ErrDeliveryMode", err)
	}
}
