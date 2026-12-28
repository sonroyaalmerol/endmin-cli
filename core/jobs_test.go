package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/toolbridge"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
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

func queued(t *testing.T, h *Host, want string) conversation.Item {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if item, ok := h.queue.Next(); ok {
			h.queue.Release()
			if strings.Contains(item.Text, want) {
				return item
			}
			continue
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("no message with %q came", want)
	return conversation.Item{}
}

func TestBridgeJobWaitLimitCancelsJob(t *testing.T) {
	f := newFixture(t, nil)
	stopDriver(t, f.host)
	f.host.callBudget = 5 * time.Millisecond
	f.host.maxJobWaits = 2
	handler := newBridgeHandler(f.host)
	job := slowJob(f.host, "job-limit", make(chan struct{}))

	first, err := handler.Await(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	if first.IsError || !strings.Contains(first.Text, "End your turn") {
		t.Fatalf("first pending result = %+v", first)
	}
	item := queued(t, f.host, "showed no progress for 2 waits")
	if !item.Governance {
		t.Fatalf("the abandoned job came back as %+v, want a harness message", item)
	}
	if job.Out.Err == nil {
		t.Fatal("job did not observe context cancellation")
	}
	if f.host.jobs.Get("job-limit") != nil || f.host.awaitingJobs() {
		t.Fatal("jobs remain tracked after the wait limit")
	}
}

// A job that shows progress is kept past the limit of waits without any, and
// past the bound on waits while no turn waits for it.
func TestBridgeJobAtWorkIsNotGivenUp(t *testing.T) {
	f := newFixture(t, nil)
	stopDriver(t, f.host)
	f.host.callBudget = 20 * time.Millisecond
	f.host.maxJobWaits = 2
	job := slowJob(f.host, "job-busy", make(chan struct{}))
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(2 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				job.Progress("editing")
			}
		}
	}()
	f.host.endPrompt()
	time.Sleep(time.Duration(3*f.host.maxJobWaits*4) * f.host.callBudget / 2)
	if f.host.jobs.Get("job-busy") == nil {
		t.Fatal("a job at work was given up while no turn waited for it")
	}
	close(stop)
	queued(t, f.host, "showed no progress")
}

func TestBridgeJobOutlivesCallBudget(t *testing.T) {
	f := newFixture(t, nil)
	stopDriver(t, f.host)
	f.host.callBudget = 20 * time.Millisecond
	// A slow machine must not see the job stall and give it up.
	f.host.maxJobWaits = 1 << 20
	handler := newBridgeHandler(f.host)
	release := make(chan struct{})
	job := slowJob(f.host, "job-1", release)
	job.Progress("Backing up 300 files")
	job.Progress("")
	if got := f.host.Activity().Doing; !strings.Contains(got, "Backing up 300 files") {
		t.Fatalf("activity = %q", got)
	}
	res, err := handler.Await(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "Backing up 300 files") || res.IsError || toolbridge.JobID(res.Text) != "job-1" || !strings.Contains(res.Text, "End your turn") {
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
	item := queued(t, f.host, "implemented")
	if !item.Governance || !strings.Contains(item.Text, "job-1") {
		t.Fatalf("result message = %+v", item)
	}
	if f.host.jobs.Get("job-1") != nil {
		t.Fatal("finished job still tracked")
	}
	again, err := handler.Call(context.Background(), WaitToolName, json.RawMessage(`{"job":"job-1"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !again.IsError {
		t.Fatalf("wait after the result came = %+v, want an error", again)
	}
}

func TestAWaitTakesAResultStillWaitingToComeAsAMessage(t *testing.T) {
	f := newFixture(t, nil)
	stopDriver(t, f.host)
	f.host.callBudget = 10 * time.Millisecond
	handler := newBridgeHandler(f.host)
	release := make(chan struct{})
	job := slowJob(f.host, "job-late", release)
	if _, err := handler.Await(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	close(release)
	testkit.WaitFor(t, 5*time.Second, func() bool { return f.host.jobs.Get("job-late") == nil && f.host.queue.Pending() > 0 }, "the queued result")
	res, err := handler.Call(context.Background(), WaitToolName, json.RawMessage(`{"job":"job-late"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || !strings.Contains(res.Text, "implemented") {
		t.Fatalf("wait = %+v, want the queued result", res)
	}
	if item, ok := f.host.queue.Next(); ok {
		f.host.queue.Release()
		t.Fatalf("message %+v still came after the wait took the result", item)
	}
}

func TestAWaitAndTheNextMessageNeverBothGetAResult(t *testing.T) {
	f := newFixture(t, nil)
	stopDriver(t, f.host)
	f.host.callBudget = 10 * time.Millisecond
	handler := newBridgeHandler(f.host)
	release := make(chan struct{})
	job := slowJob(f.host, "job-once", release)
	if _, err := handler.Await(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	f.host.callBudget = time.Second
	waited := make(chan string, 1)
	go func() {
		res, _ := handler.Await(context.Background(), job)
		waited <- res.Text
	}()
	close(release)
	text := <-waited
	time.Sleep(50 * time.Millisecond)
	item, ok := f.host.queue.Next()
	if ok {
		f.host.queue.Release()
	}
	gotWait := strings.Contains(text, "implemented")
	gotMessage := ok && strings.Contains(item.Text, "implemented")
	if gotWait == gotMessage {
		t.Fatalf("wait %q and message %+v: want the result exactly once", text, item)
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
	firstTimer := time.NewTimer(30 * time.Second)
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

func TestBridgeJobsOutliveTheirTurnAndComeBackAsTheNextMessage(t *testing.T) {
	f := newFixture(t, nil)
	stopDriver(t, f.host)
	release := make(chan struct{})
	job := slowJob(f.host, "job-3", release)
	f.host.endPrompt()
	select {
	case <-job.Done:
		t.Fatal("the turn end cancelled the job")
	case <-time.After(20 * time.Millisecond):
	}
	if !f.host.awaitingJobs() {
		t.Fatal("the host does not know it awaits a job")
	}
	close(release)
	item := queued(t, f.host, "implemented")
	if !item.Governance || item.User {
		t.Fatalf("the result came as %+v, want a harness message", item)
	}
	if f.host.awaitingJobs() {
		t.Fatal("the job is still awaited after its result came")
	}
}

func TestAbortCancelsAJobThatOutlivedItsTurn(t *testing.T) {
	f := newFixture(t, nil)
	stopDriver(t, f.host)
	job := slowJob(f.host, "job-4", make(chan struct{}))
	f.host.endPrompt()
	if err := f.host.Abort(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-job.Done
	time.Sleep(20 * time.Millisecond)
	if item, ok := f.host.queue.Next(); ok {
		t.Fatalf("an aborted job came back as %+v", item)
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
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case text := <-results:
		if !strings.Contains(text, "use the v2 API instead") || !strings.Contains(text, "end your turn") {
			t.Fatalf("early result = %q, want the message and to end the turn", text)
		}
	case <-timer.C:
		t.Fatal("the waiting call did not wake for the steer message")
	}
	if f.host.jobs.Get("job-steer") == nil {
		t.Fatal("the job must keep running after the agent is told about the message")
	}

	close(release)
	if item := queued(t, f.host, "implemented"); !strings.Contains(item.Text, "job-steer") {
		t.Fatalf("result message = %+v", item)
	}
}

func TestReadsMayJoinARunningReadButNotAChange(t *testing.T) {
	f := newFixture(t, nil)
	handler := newBridgeHandler(f.host)
	if !handler.Parallel(toolloop.ReadFileToolName) || handler.Parallel(toolloop.RunProgramToolName) || handler.Parallel(toolloop.EditFileToolName) || handler.Parallel(AskUserToolName) || !handler.Parallel(WaitToolName) {
		t.Fatal("only tools that read may overlap")
	}
	release := make(chan struct{})
	defer close(release)
	job := slowJob(f.host, "reading", release)
	job.Parallel = true
	if _, busy := handler.Busy(toolloop.ReadFileToolName); busy {
		t.Fatal("a read had to wait for another read")
	}
	if _, busy := handler.Busy(toolloop.RunProgramToolName); !busy {
		t.Fatal("run_program ran beside a read")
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

func TestOpsTaskRunsInTheBackgroundWithoutBlockingReads(t *testing.T) {
	t.Setenv("TEST_API_KEY", "fixture")
	started := make(chan struct{})
	f := newFixture(t, func(opts *Options) {
		opts.Models = spec.ModelConfig{
			Providers: map[string]spec.Provider{"test": {BaseURL: "http://example.test/v1", Tools: spec.BoolPtr(true)}},
			Roles:     map[spec.Role][]string{spec.Technician: {"test/worker"}},
		}
		opts.Doer = quotaDoer(func(req *http.Request) (*http.Response, error) {
			close(started)
			<-req.Context().Done()
			return nil, req.Context().Err()
		})
	})
	f.host.callBudget = 10 * time.Millisecond
	f.host.maxJobWaits = 1 << 20
	handler := newBridgeHandler(f.host)
	if mcp.ReadsOnly(handler, ops.TaskName) {
		t.Fatal("ops_task is annotated read-only although it makes changes")
	}
	result, err := handler.Call(context.Background(), ops.TaskName, json.RawMessage(`{"task":"look at cloudflare","targets":["cloudflare"]}`), nil)
	if err != nil || result.IsError || toolbridge.JobID(result.Text) == "" {
		t.Fatalf("ops_task = %+v, %v; want a job still running", result, err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool {
		select {
		case <-started:
			return true
		default:
			return false
		}
	}, "the ops task reached its model")
	if _, busy := handler.Busy(toolloop.ReadFileToolName); busy {
		t.Fatal("a read had to wait for a running ops task")
	}
	if _, busy := handler.Busy(toolloop.RunProgramToolName); !busy {
		t.Fatal("run_program ran beside a running ops task")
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

// A job killed by a shutdown finishes before the run is kept for the last
// time; its result then waits in the queue, which the restart loses, so the
// job is still owed and the restored run must be told.
func TestAJobWhoseResultWaitsUndeliveredIsStillOwed(t *testing.T) {
	f := newFixture(t, nil)
	stopDriver(t, f.host)
	f.host.callBudget = time.Millisecond
	handler := newBridgeHandler(f.host)
	release := make(chan struct{})
	job := slowJob(f.host, "job-owed", release)
	if _, err := handler.Await(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if got := f.host.backgroundJobs(); len(got) != 1 || got[0] != "implement_worker" {
		t.Fatalf("running job: backgroundJobs = %q", got)
	}
	close(release)
	testkit.WaitFor(t, 5*time.Second, func() bool { return len(f.host.queue.JobResults()) == 1 }, "the result queued")
	if got := f.host.backgroundJobs(); len(got) != 1 || got[0] != "implement_worker" {
		t.Fatalf("finished job with its result undelivered: backgroundJobs = %q", got)
	}
	if _, ok := f.host.takeFinishedJob("job-owed"); !ok {
		t.Fatal("the result was not queued")
	}
	if got := f.host.backgroundJobs(); len(got) != 0 {
		t.Fatalf("delivered job: backgroundJobs = %q", got)
	}
}

// A test suite outlasts what an agent waits for a tool, so it goes on as a job
// and its result comes back, past the gate that hides secrets.
func TestALongWorkspaceCallGoesOnInTheBackground(t *testing.T) {
	f := newFixture(t, nil)
	stopDriver(t, f.host)
	f.host.driverCtx = t.Context()
	f.host.setEntries(stageEntries(workflow.StageExecute))
	f.host.SetActive([]string{toolloop.RunProgramToolName})
	f.host.vault.Protect("service", "k3y-9fA2bC7d")
	f.host.callBudget = 200 * time.Millisecond
	f.host.maxJobWaits = 1 << 20
	handler := newBridgeHandler(f.host)
	if err := os.WriteFile(filepath.Join(f.host.Cwd(), "slow.sh"), []byte("sleep 2; echo finished k3y-9fA2bC7d\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	quick, err := handler.Call(t.Context(), toolloop.RunProgramToolName, json.RawMessage(`{"argv":["echo","quick"]}`), nil)
	if err != nil || quick.IsError || !strings.Contains(quick.Text, "quick") && toolbridge.JobID(quick.Text) == "" {
		t.Fatalf("quick = %+v, %v", quick, err)
	}
	if toolbridge.JobID(quick.Text) != "" {
		queued(t, f.host, "quick")
	}
	slow, err := handler.Call(t.Context(), toolloop.RunProgramToolName, json.RawMessage(`{"argv":["sh","./slow.sh"]}`), nil)
	if err != nil || slow.IsError || toolbridge.JobID(slow.Text) == "" {
		t.Fatalf("slow = %+v, %v, want a notice that it runs on", slow, err)
	}
	if item := queued(t, f.host, "finished"); strings.Contains(item.Text, "k3y-9fA2bC7d") {
		t.Fatalf("the result came with the secret in it: %q", item.Text)
	}
}

func TestALongWaitGoesOnInTheBackground(t *testing.T) {
	f := newFixture(t, nil)
	stopDriver(t, f.host)
	f.host.driverCtx = t.Context()
	f.host.setEntries(stageEntries(workflow.StageExecute))
	f.host.SetActive([]string{toolloop.WaitUntilToolName})
	f.host.callBudget = 200 * time.Millisecond
	f.host.maxJobWaits = 1 << 20
	handler := newBridgeHandler(f.host)

	result, err := handler.Call(t.Context(), toolloop.WaitUntilToolName, json.RawMessage(`{"seconds":1}`), nil)
	if err != nil || result.IsError || toolbridge.JobID(result.Text) == "" {
		t.Fatalf("wait_until = %+v, %v; want a notice that it runs on as a job", result, err)
	}
	if item := queued(t, f.host, "Waited 1s."); !item.Governance {
		t.Fatalf("result message = %+v, want a harness message", item)
	}
}

func TestACancelledWorkspaceCallStopsItsCommand(t *testing.T) {
	f := newFixture(t, nil)
	stopDriver(t, f.host)
	f.host.driverCtx = t.Context()
	f.host.setEntries(stageEntries(workflow.StageExecute))
	f.host.SetActive([]string{toolloop.RunProgramToolName})
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	began := time.Now()
	_, err := newBridgeHandler(f.host).Call(ctx, toolloop.RunProgramToolName, json.RawMessage(`{"argv":["sleep","30"]}`), nil)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 15*time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(began))
	}
	if f.host.awaitingJobs() {
		t.Fatal("a cancelled command is still owed")
	}
}

func TestBackgroundScoutsDeliverOnePromptAndAllowSteering(t *testing.T) {
	f := newFixture(t, nil)
	h := f.host
	stopDriver(t, h)
	releases := make([]chan struct{}, 4)
	for i, id := range []string{"one", "two", "three", "four"} {
		releases[i] = make(chan struct{})
		job := slowJob(h, id, releases[i])
		job.Tool = coding.ToolDiscoverWorkerName
		job.Parallel = true
	}
	h.endPrompt()
	for i, release := range releases {
		close(release)
		testkit.WaitFor(t, 5*time.Second, func() bool { return len(h.queue.JobResults()) == i+1 }, "scout result")
		if i < len(releases)-1 {
			if got, ok := h.queue.Next(); ok {
				t.Fatalf("premature prompt = %q", got.Text)
			}
			h.queue.Push(conversation.Item{User: true, Steer: true, Text: "change scope"})
			if got, ok := h.queue.Next(); !ok || got.Text != "change scope" {
				t.Fatalf("steering = %+v, %v", got, ok)
			}
			h.queue.Release()
		}
	}
	if got, ok := h.queue.Next(); !ok || strings.Count(got.Text, "implemented") != 4 {
		t.Fatalf("grouped prompt = %q, %v", got.Text, ok)
	}
	if h.queue.Pending() != 0 {
		t.Fatal("duplicate scout result")
	}
}
