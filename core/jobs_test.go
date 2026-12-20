package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/toolbridge"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func slowJob(h *Host, id string, release <-chan struct{}) *toolbridge.Job {
	ctx, cancel := context.WithCancel(context.Background())
	job := toolbridge.NewJob(id, "implement_worker", cancel)
	h.jobs.Add(job)
	go func() {
		defer close(job.Done)
		select {
		case <-release:
			job.Out = toolbridge.JobOutcome{Text: "implemented"}
		case <-ctx.Done():
			job.Out = toolbridge.JobOutcome{Err: ctx.Err()}
		}
	}()
	return job
}

func TestBridgeJobWaitLimitCancelsJob(t *testing.T) {
	f := newFixture(t, nil)
	f.host.callBudget = 5 * time.Millisecond
	f.host.maxJobWaits = 2
	handler := newBridgeHandler(f.host)
	job := slowJob(f.host, "job-limit", make(chan struct{}))

	first, err := handler.Await(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	if first.IsError || !strings.Contains(first.Text, "1 of 2 waits without progress") {
		t.Fatalf("first pending result = %+v", first)
	}
	second, err := handler.Call(context.Background(), WaitToolName, json.RawMessage(`{"job":"job-limit"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !second.IsError || !strings.Contains(second.Text, "showed no progress for 2 waits") {
		t.Fatalf("abandoned result = %+v", second)
	}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-job.Done:
	case <-timer.C:
		t.Fatal("job kept running after the wait limit")
	}
	if job.Out.Err == nil {
		t.Fatal("job did not observe context cancellation")
	}
	if f.host.jobs.Get("job-limit") != nil || f.host.jobs.Pending() != nil {
		t.Fatal("jobs remain tracked after the wait limit")
	}
}

// A job that shows progress is waited for past the limit of waits without
// any, up to a bound.
func TestBridgeJobAtWorkIsNotGivenUp(t *testing.T) {
	f := newFixture(t, nil)
	f.host.callBudget = 5 * time.Millisecond
	f.host.maxJobWaits = 2
	handler := newBridgeHandler(f.host)
	job := slowJob(f.host, "job-busy", make(chan struct{}))
	for i := range 4 {
		job.Progress("edited a file")
		res, err := handler.Await(context.Background(), job)
		if err != nil || res.IsError {
			t.Fatalf("wait %d gave up a job at work: %+v %v", i+1, res, err)
		}
	}
	for range 4 {
		job.Progress("still editing")
		res, err := handler.Await(context.Background(), job)
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			return
		}
	}
	t.Fatal("a job at work was waited for without end")
}

func TestBridgeJobOutlivesCallBudget(t *testing.T) {
	f := newFixture(t, nil)
	f.host.callBudget = 20 * time.Millisecond
	handler := newBridgeHandler(f.host)
	release := make(chan struct{})
	job := slowJob(f.host, "job-1", release)

	res, err := handler.Await(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || !strings.Contains(res.Text, "job-1") || !strings.Contains(res.Text, WaitToolName) {
		t.Fatalf("pending result = %+v", res)
	}
	select {
	case <-job.Done:
		t.Fatal("job stopped when the call budget expired")
	default:
	}

	busy, err := handler.Call(context.Background(), "read_file", json.RawMessage(`{"path":"x"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !busy.IsError || !strings.Contains(busy.Text, "job-1") {
		t.Fatalf("busy result = %+v", busy)
	}

	close(release)
	f.host.callBudget = time.Second
	done, err := handler.Call(context.Background(), WaitToolName, json.RawMessage(`{"job":"job-1"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if done.IsError || done.Text != "implemented" {
		t.Fatalf("wait result = %+v", done)
	}
	if f.host.jobs.Get("job-1") != nil {
		t.Fatal("finished job still tracked")
	}
	again, err := handler.Call(context.Background(), WaitToolName, json.RawMessage(`{"job":"job-1"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !again.IsError {
		t.Fatalf("second wait = %+v, want an error", again)
	}
}

func TestBridgeJobCancelledWithCall(t *testing.T) {
	f := newFixture(t, nil)
	f.host.callBudget = time.Minute
	handler := newBridgeHandler(f.host)
	job := slowJob(f.host, "job-2", make(chan struct{}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := handler.Await(ctx, job); !errors.Is(err, context.Canceled) {
		t.Fatalf("await err = %v, want canceled", err)
	}
	firstTimer := time.NewTimer(time.Second)
	defer firstTimer.Stop()
	select {
	case <-job.Done:
	case <-firstTimer.C:
		t.Fatal("job kept running after its call was cancelled")
	}
	if f.host.jobs.Get("job-2") != nil {
		t.Fatal("cancelled job still tracked")
	}
}

func TestBridgeJobsCancelledAtTurnEnd(t *testing.T) {
	f := newFixture(t, nil)
	job := slowJob(f.host, "job-3", make(chan struct{}))
	f.host.endPrompt()
	secondTimer := time.NewTimer(time.Second)
	defer secondTimer.Stop()
	select {
	case <-job.Done:
	case <-secondTimer.C:
		t.Fatal("job outlived the turn")
	}
	if f.host.jobs.Pending() != nil {
		t.Fatal("jobs remain after the turn ended")
	}
}

// Agents such as agy never pull steering, so a message typed while a worker
// runs must reach them through the bridge call they are blocked on.
func TestBridgeJobWaitDeliversSteeringToAnAgentThatCannotPullIt(t *testing.T) {
	f := newFixture(t, nil)
	stopDriver(t, f.host)
	f.host.callBudget = time.Minute
	handler := newBridgeHandler(f.host)
	session, err := f.host.sess.currentSession()
	if err != nil {
		t.Fatal(err)
	}
	f.host.queue.BeginPrompt(session)
	defer f.host.queue.EndPrompt()
	release := make(chan struct{})
	job := slowJob(f.host, "job-steer", release)

	results := make(chan string, 1)
	go func() {
		res, err := handler.Await(context.Background(), job)
		if err != nil {
			results <- err.Error()
			return
		}
		results <- res.Text
	}()
	f.host.sendInput("use the v2 API instead", spec.SendOpts{DeliverAs: DeliverAsSteer}, true)
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case text := <-results:
		if !strings.Contains(text, "use the v2 API instead") || !strings.Contains(text, `{"job":"job-steer"}`) {
			t.Fatalf("early result = %q, want the message and how to keep waiting", text)
		}
	case <-timer.C:
		t.Fatal("the waiting call did not wake for the steer message")
	}
	if f.host.jobs.Get("job-steer") == nil {
		t.Fatal("the job must keep running after the agent is told about the message")
	}

	f.host.sendInput("also add a test", spec.SendOpts{DeliverAs: DeliverAsSteer}, true)
	close(release)
	<-job.Done
	done, err := handler.Call(context.Background(), WaitToolName, json.RawMessage(`{"job":"job-steer"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(done.Text, "implemented") || !strings.Contains(done.Text, "also add a test") {
		t.Fatalf("wait result = %q, want the job result with the queued message appended", done.Text)
	}
}

func TestReadsMayJoinARunningReadButNotAChange(t *testing.T) {
	f := newFixture(t, nil)
	handler := newBridgeHandler(f.host)
	if !handler.Parallel(toolloop.ReadFileToolName) || handler.Parallel(toolloop.BashToolName) || handler.Parallel(toolloop.EditFileToolName) || handler.Parallel(AskUserToolName) || !handler.Parallel(WaitToolName) {
		t.Fatal("only tools that read may overlap")
	}
	release := make(chan struct{})
	defer close(release)
	job := slowJob(f.host, "reading", release)
	job.Parallel = true
	if _, busy := handler.Busy(toolloop.ReadFileToolName); busy {
		t.Fatal("a read had to wait for another read")
	}
	if _, busy := handler.Busy(toolloop.BashToolName); !busy {
		t.Fatal("bash ran beside a read")
	}
	slowJob(f.host, "changing", release)
	if _, busy := handler.Busy(toolloop.ReadFileToolName); !busy {
		t.Fatal("a read ran beside a change")
	}
}

func TestAStageDoesNotEndBeforeItHeardWhatTheUserWrote(t *testing.T) {
	f := newFixture(t, nil)
	stopDriver(t, f.host)
	handler := newBridgeHandler(f.host)
	session, err := f.host.sess.currentSession()
	if err != nil {
		t.Fatal(err)
	}
	f.host.queue.BeginPrompt(session)
	defer f.host.queue.EndPrompt()
	f.host.queue.Push(conversation.Item{Text: "keep it to one flag", Steer: true, User: true})
	f.host.queue.Push(conversation.Item{Text: "and document it", Steer: true, User: true})
	f.host.queue.Push(conversation.Item{Text: "then add a /wine command", User: true})
	held, err := handler.Call(t.Context(), "workflow_handoff", json.RawMessage(`{"markdown":"# Design","outcome":"advance"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !held.IsError || !strings.Contains(held.Text, "keep it to one flag") || !strings.Contains(held.Text, "and document it") || !strings.Contains(held.Text, "jump") {
		t.Fatalf("handoff = %+v, want it held with both messages and the way back", held)
	}
	if strings.Contains(held.Text, "/wine") || f.host.queue.Pending() != 1 {
		t.Fatalf("the follow-up for after the run was taken, or steering was left: %d pending", f.host.queue.Pending())
	}
}

func TestBackgroundJobAnswersAtOnceAndLeavesReadsFree(t *testing.T) {
	f := newFixture(t, nil)
	handler := newBridgeHandler(f.host)
	release := make(chan struct{})
	job := slowJob(f.host, "scout-1", release)
	job.Tool = coding.ToolDiscoverWorkerName
	job.Parallel = true

	notice := handler.Detach(job)
	if notice.IsError || !strings.Contains(notice.Text, `{"job":"scout-1"}`) {
		t.Fatalf("notice = %+v, want how to wait for scout-1", notice)
	}
	if m := toolbridge.JobID(notice.Text); m != "scout-1" {
		t.Fatalf("the event fold finds job %v in %q, want scout-1", m, notice.Text)
	}
	if _, busy := handler.Busy(toolloop.ReadFileToolName); busy {
		t.Fatal("a read had to wait for a background scout")
	}
	if _, busy := handler.Busy(coding.ToolImplementWorkerName); !busy {
		t.Fatal("a change ran beside a background scout")
	}

	close(release)
	done, err := handler.Call(context.Background(), WaitToolName, json.RawMessage(`{"job":"scout-1"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if done.IsError || !strings.HasPrefix(done.Text, "implemented") {
		t.Fatalf("wait result = %+v, want the job's result", done)
	}
}

func TestDiscoverWorkerMayRunInTheBackground(t *testing.T) {
	for _, tool := range coding.Describe(spec.ModelConfig{}).Tools {
		if tool.Name != coding.ToolDiscoverWorkerName {
			continue
		}
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(tool.Parameters, &schema); err != nil {
			t.Fatal(err)
		}
		if _, ok := schema.Properties[toolbridge.BackgroundParam]; !ok {
			t.Fatalf("%s does not declare %s", tool.Name, toolbridge.BackgroundParam)
		}
		if tool.ExecutionMode != adapter.ExecutionParallel {
			t.Fatalf("%s runs %q, want parallel: it only reads", tool.Name, tool.ExecutionMode)
		}
		return
	}
	t.Fatal("no discover worker described")
}

// A turn that handed off is not cancelled, which an agent would show as a
// failed handoff; what it still calls is refused, and only a model that
// does not stop is cancelled.
func TestAHandedOffTurnEndsByItself(t *testing.T) {
	f := newFixture(t, nil)
	h := f.host
	if text, ended := h.pastEnd(); ended || text != "" {
		t.Fatal("a turn that did not hand off is ended")
	}
	h.queue.SetTerminate()
	for call := 1; call <= 2; call++ {
		if text, ended := h.pastEnd(); !ended || !strings.Contains(text, "End your turn") {
			t.Fatalf("call %d after the handoff: %q", call, text)
		}
	}
	if !h.queue.TakeTerminate() {
		t.Fatal("the turn does not end as handed off")
	}
	if _, ended := h.pastEnd(); ended {
		t.Fatal("the next turn is refused too")
	}
}
