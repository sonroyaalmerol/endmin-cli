package conversation

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func newQueue() *RunQueue {
	return NewRunQueue(func(text string) bool { return strings.HasPrefix(text, "/") }, "", "", nil)
}

func TestQueueNextMergesInAllMode(t *testing.T) {
	q := newQueue()
	q.SetModes(DeliveryAll, DeliveryAll)
	q.Push(Item{Text: "first", User: true, FollowUp: true})
	q.Push(Item{Text: "second", User: true, FollowUp: true})
	q.Push(Item{Text: "third", User: true, FollowUp: true})
	item, ok := q.Next()
	if !ok || item.Text != "first\n\nsecond\n\nthird" {
		t.Fatalf("merged item = %q, %v", item.Text, ok)
	}
	if _, ok := q.Next(); ok {
		t.Fatal("all-mode merge left extra items behind")
	}
}

func TestQueueNextDoesNotMergeCommands(t *testing.T) {
	q := newQueue()
	q.SetModes(DeliveryAll, DeliveryAll)
	q.Push(Item{Text: "first", User: true, FollowUp: true})
	q.Push(Item{Text: "/workflow-next", User: true, FollowUp: true})
	item, ok := q.Next()
	if !ok || item.Text != "first" {
		t.Fatalf("first item = %q, %v", item.Text, ok)
	}
	next, ok := q.Next()
	if !ok || next.Text != "/workflow-next" {
		t.Fatalf("command item = %q, %v", next.Text, ok)
	}
}

func TestQueueClearUserKeepsGovernanceAndCommands(t *testing.T) {
	q := newQueue()
	q.Push(Item{Text: "steer", Steer: true, User: true})
	q.Push(Item{Text: "governance", Governance: true})
	q.Push(Item{Command: "workflow-next"})
	q.Push(Item{Text: "follow", User: true, FollowUp: true})
	cleared := q.ClearUser()
	if !slices.Equal(cleared.Steering, []string{"steer"}) || !slices.Equal(cleared.FollowUp, []string{"follow"}) {
		t.Fatalf("cleared queue = %+v", cleared)
	}
	if q.Pending() != 2 {
		t.Fatalf("pending = %d, want 2", q.Pending())
	}
	governance, ok := q.Next()
	if !ok || !governance.Governance {
		t.Fatalf("first remaining = %+v, %v", governance, ok)
	}
	command, ok := q.Next()
	if !ok || command.Command != "workflow-next" {
		t.Fatalf("second remaining = %+v, %v", command, ok)
	}
	if _, ok := q.Next(); ok {
		t.Fatal("clearUser dropped non-user items unexpectedly")
	}
	data, err := json.Marshal(cleared)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"steering":["steer"],"followUp":["follow"]}` {
		t.Fatalf("cleared json = %s", data)
	}
	empty := q.ClearUser()
	data, err = json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"steering":[],"followUp":[]}` {
		t.Fatalf("empty cleared json = %s", data)
	}
}

func TestQueueAbortRestoresClaimedItem(t *testing.T) {
	q := newQueue()
	q.Push(Item{Text: "claimed follow", User: true, FollowUp: true})
	item, ok := q.Next()
	if !ok || item.Text != "claimed follow" {
		t.Fatalf("claimed item = %q, %v", item.Text, ok)
	}
	session, prompting, removed := q.Abort()
	if session != nil || prompting {
		t.Fatalf("abort state = %v, %v", session, prompting)
	}
	if len(removed) != 1 || removed[0].Text != "claimed follow" {
		t.Fatalf("removed = %+v", removed)
	}
	if !q.TakeAborted() {
		t.Fatal("abort after claim did not set the aborted flag")
	}
	cleared := q.ClearUser()
	if len(cleared.Steering) != 0 || len(cleared.FollowUp) != 0 {
		t.Fatalf("queue after abort = %+v, want empty", cleared)
	}
}

func TestQueueReleaseClearsStaleClaimAndAbort(t *testing.T) {
	q := newQueue()
	q.Push(Item{Text: "claimed follow", User: true, FollowUp: true})
	if _, ok := q.Next(); !ok {
		t.Fatal("next did not pop the queued item")
	}
	q.Abort()
	if !q.TakeAborted() {
		t.Fatal("abort did not set the aborted flag")
	}
	q.Release()
	q.Push(Item{Text: "next prompt", User: true})
	if _, ok := q.Next(); !ok {
		t.Fatal("next did not pop the next prompt")
	}
	if q.TakeAborted() {
		t.Fatal("release left the aborted flag set")
	}
	q.Release()
	if _, prompting, removed := q.Abort(); prompting || len(removed) != 0 {
		t.Fatalf("abort after release = %v, %+v", prompting, removed)
	}
}

func TestGuardBlockedStopsRepeatedNoticeUntilReset(t *testing.T) {
	q := newQueue()
	if q.GuardBlocked("blocked: edit") {
		t.Fatal("first notice was treated as repeated")
	}
	if got := q.TakeNotice(); got != "blocked: edit" {
		t.Fatalf("first notice = %q, want blocked: edit", got)
	}
	if q.GuardBlocked("blocked: bash") {
		t.Fatal("a different notice was treated as repeated")
	}
	if got := q.TakeNotice(); got != "blocked: bash" {
		t.Fatalf("second notice = %q, want blocked: bash", got)
	}
	if !q.GuardBlocked("blocked: edit") {
		t.Fatal("a repeated notice did not stop re-prompting")
	}
	if got := q.TakeNotice(); got != "" {
		t.Fatalf("repeated notice was still delivered as %q", got)
	}
	q.ReviewGuard(false)
	if q.GuardBlocked("blocked: edit") {
		t.Fatal("notice after reset was treated as repeated")
	}
	if got := q.TakeNotice(); got != "blocked: edit" {
		t.Fatalf("notice after reset = %q, want blocked: edit", got)
	}
}

func TestQueueDropHarnessSteerKeepsTypedAndCommands(t *testing.T) {
	q := newQueue()
	q.Push(Item{Text: "scope drift", Steer: true})
	q.Push(Item{Text: "/workflow-next --auto"})
	q.Push(Item{Text: "typed steer", Steer: true, User: true})
	q.Push(Item{Text: "scope drift again", Steer: true})
	q.DropHarnessSteer()
	var got []string
	for {
		item, ok := q.Next()
		if !ok {
			break
		}
		got = append(got, item.Text)
	}
	if want := []string{"typed steer", "/workflow-next --auto"}; !slices.Equal(got, want) {
		t.Fatalf("queue after drop = %q, want %q", got, want)
	}
}

func TestGroupHoldsOnlySuccessfulResultsUntilLastJob(t *testing.T) {
	q := newQueue()
	q.Push(Item{Job: "a", JobTool: "scout", Text: "first", Governance: true})
	q.GroupJobs("scout", []string{"a", "b", "c"}, 12)
	q.Push(Item{Job: "b", JobTool: "scout", Text: "failed", JobFailed: true, Governance: true})
	if item, ok := q.Next(); !ok || !item.JobFailed {
		t.Fatalf("failure = %+v, %v", item, ok)
	}
	q.Release()
	if item, ok := q.Next(); ok {
		t.Fatalf("early result = %+v", item)
	}
	q.Push(Item{Job: "c", JobTool: "scout", Text: "third", Governance: true})
	if item, ok := q.Next(); !ok || item.Text != "first\n\nthird" {
		t.Fatalf("results = %+v, %v", item, ok)
	}
}

func TestGroupDoesNotDropLargeOrExplicitlyCollectedResults(t *testing.T) {
	q := newQueue()
	q.GroupJobs("scout", []string{"a", "b", "c"}, 8)
	for _, id := range []string{"a", "b", "c"} {
		q.Push(Item{Job: id, JobTool: "scout", Text: "result " + id, Governance: true})
	}
	if item, ok := q.TakeJob("b"); !ok || item.Text != "result b" {
		t.Fatalf("explicit wait = %+v, %v", item, ok)
	}
	for _, id := range []string{"a", "c"} {
		if item, ok := q.Next(); !ok || item.Text != "result "+id {
			t.Fatalf("result = %+v, %v", item, ok)
		}
		q.Release()
	}
	if q.Pending() != 0 {
		t.Fatal("extra results")
	}
}
