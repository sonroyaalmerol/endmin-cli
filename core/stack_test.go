package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/routing"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/changes"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/call"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/home"
)

// fakeWorkflows registers home and a fake workflow for each name, which
// call each other with workflow_start, and returns their drivers.
func fakeWorkflows(t *testing.T, names ...string) map[string]*opsDriver {
	t.Helper()
	drivers := map[string]*opsDriver{}
	var workflows []adapter.Type
	for _, name := range names {
		driver := &opsDriver{}
		drivers[name] = driver
		workflows = append(workflows, adapter.Type{
			Name:        name,
			Title:       strings.ToUpper(name[:1]) + name[1:],
			Lead:        spec.Orchestrator,
			Description: "The " + name + " workflow.",
			Prompt:      testSource(t, "test/"+name, opsPrompt).Text(),
			Describe:    func(spec.ModelConfig) adapter.Description { return adapter.Description{} },
			New: func(deps adapter.Deps) (adapter.Driver, error) {
				driver.finish = deps.Finish
				return driver, nil
			},
		})
	}
	saved := builtinTypes
	calls := func(t adapter.Type) []adapter.Lending { return []adapter.Lending{call.Lending(workflows, t.Name)} }
	builtinTypes = routing.Crossed(append([]adapter.Type{home.Type(workflows)}, workflows...), calls)
	t.Cleanup(func() { builtinTypes = saved })
	return drivers
}

func (d *opsDriver) record() ([]adapter.Brief, []adapter.Call, []adapter.Return, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.briefs), slices.Clone(d.calls), slices.Clone(d.returns), d.stopped
}

func (f *hostFixture) front() string { return f.host.driver.TypeName() }

func (f *hostFixture) stackNames() string {
	var names []string
	for _, frame := range f.host.stackFrames() {
		names = append(names, frame.Workflow)
	}
	return strings.Join(names, ">")
}

func (f *hostFixture) inFront(t *testing.T, stack string) {
	t.Helper()
	testkit.WaitFor(t, 5*time.Second, func() bool {
		started := f.host.homeInFront() || f.host.workflowRun() != ""
		return f.stackNames() == stack && started && len(f.host.stack.log.Stack()) == strings.Count(stack, ">") && !f.host.queue.Busy()
	}, "the stack "+stack)
}

// Ops calls build, which comes in front; when build ends, ops carries on in
// a new session with build's report, the files it changed and its own
// checkpoint, and the transcript keeps who called whom.
func TestAWorkflowCallsAnotherAndCarriesOnWithItsReport(t *testing.T) {
	drivers := fakeWorkflows(t, "ops", "build")
	f := newFixture(t, atHome)
	if err := f.host.Input(t.Context(), "/ops fix the crash on empty config", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops")
	opsRun := f.host.workflowRun()
	if err := f.host.callWorkflow(adapter.Call{Workflow: "build", Why: "the loader needs a fix", Brief: adapter.Brief{Task: "make the loader accept an empty config"}}); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops>build")
	if _, calls, _, _ := drivers["ops"].record(); len(calls) != 1 || calls[0].Workflow != "build" {
		t.Fatalf("ops paused for %+v", calls)
	}
	if briefs, _, _, _ := drivers["build"].record(); len(briefs) != 1 || briefs[0].Task != "make the loader accept an empty config" {
		t.Fatalf("build started from %+v", briefs)
	}

	if err := f.host.callWorkflow(adapter.Call{Workflow: "ops", Why: "redeploy", Brief: adapter.Brief{Task: "x"}}); err == nil || !strings.Contains(err.Error(), "waiting") {
		t.Fatalf("a call to a workflow in the stack: %v", err)
	}
	if err := f.host.callWorkflow(adapter.Call{Workflow: "build", Why: "again", Brief: adapter.Brief{Task: "x"}}); err == nil {
		t.Fatal("a workflow called itself")
	}

	if err := os.WriteFile(filepath.Join(f.host.opts.Cwd, "loader.go"), []byte("package loader\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.host.workflowFinished(adapter.Finished{Outcome: adapter.OutcomeDone, Report: "The loader accepts an empty config.", Value: json.RawMessage(`{"remaining":["retry the push"]}`), Checks: []adapter.Check{{Command: "go test ./...", Passed: true}}})
	f.inFront(t, "home>ops")
	_, _, returns, _ := drivers["ops"].record()
	if len(returns) != 1 {
		t.Fatalf("ops carried on %d times", len(returns))
	}
	ret := returns[0]
	if ret.RunID != opsRun || ret.Result == nil || ret.Result.Report != "The loader accepts an empty config." || ret.Call == nil || ret.Call.Why != "the loader needs a fix" {
		t.Fatalf("return = %+v", ret)
	}
	if !slices.Contains(ret.Result.Changed, "loader.go") || ret.Checkpoint != "ops checkpoint" || !strings.Contains(ret.Conversation, "You called the build workflow") {
		t.Fatalf("return lacks the change, the checkpoint or the run's part: %+v", ret)
	}
	if ret.Brief.Task != "fix the crash on empty config" {
		t.Fatalf("return brief = %+v", ret.Brief)
	}
	if string(ret.Result.Value) != `{"remaining":["retry the push"]}` || len(ret.Result.Checks) != 1 || ret.Result.Checks[0].Command != "go test ./..." || !ret.Result.Checks[0].Passed {
		t.Fatalf("return result = %+v; want the called run's value and checks handed back", ret.Result)
	}
	var ended []transcript.Item
	for _, item := range f.host.stack.log.Items() {
		if item.Kind == transcript.Ended {
			ended = append(ended, item)
		}
	}
	if len(ended) != 1 || string(ended[0].Value) != `{"remaining":["retry the push"]}` || len(ended[0].Checks) != 1 || ended[0].Checks[0].Command != "go test ./..." {
		t.Fatalf("ended item = %+v; want the called run's value and checks logged with it", ended)
	}
	if row := f.host.metrics.Events(metrics.CallScope{RunID: ended[0].RunID}); !slices.ContainsFunc(row, func(env metrics.Envelope) bool {
		return env.Kind == "event" && strings.Contains(string(env.Data), `"kind":"run_finished","subject":"done"`)
	}) {
		t.Fatalf("metrics of run %s = %+v; want its end recorded", ended[0].RunID, row)
	}
	if kinds := strings.Join(f.kinds(), ","); kinds != "asked,started,paused,started,ended" {
		t.Fatalf("transcript = %s", kinds)
	}

	f.host.workflowFinished(adapter.Finished{Outcome: adapter.OutcomeDone, Report: "Fixed and redeployed."})
	f.inFront(t, "home")
	testkit.WaitFor(t, 5*time.Second, func() bool { return strings.Contains(lastSystemPrompt(f), "Fixed and redeployed.") }, "home's new session")
	if prompt := lastSystemPrompt(f); !strings.Contains(prompt, "Fixed and redeployed.") || !strings.Contains(prompt, "called by run "+opsRun) {
		t.Fatalf("home's new session lacks how the runs went:\n%s", prompt)
	}
}

// A callee that cannot start leaves its caller in front, told why.
func TestACallThatCannotStartLetsTheCallerCarryOn(t *testing.T) {
	drivers := fakeWorkflows(t, "ops", "build")
	f := newFixture(t, atHome)
	if err := f.host.Input(t.Context(), "/ops restart nginx", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops")
	drivers["build"].startErr = errors.New("no model for build")
	if err := f.host.callWorkflow(adapter.Call{Workflow: "build", Why: "needs a fix", Brief: adapter.Brief{Task: "fix it"}}); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { _, _, returns, _ := drivers["ops"].record(); return len(returns) == 1 }, "ops to carry on")
	f.inFront(t, "home>ops")
	_, _, returns, _ := drivers["ops"].record()
	if r := returns[0].Result; r == nil || r.Outcome != adapter.OutcomeBlocked || !strings.Contains(r.Report, "no model for build") {
		t.Fatalf("result = %+v", r)
	}
}

func TestACallThatCannotPauseIsRefusedAndLeavesNoCallPending(t *testing.T) {
	drivers := fakeWorkflows(t, "ops", "build")
	f := newFixture(t, atHome)
	if err := f.host.Input(t.Context(), "/ops restart nginx", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops")
	errNoCheckpoint := errors.New("checkpoint not saved")
	drivers["ops"].suspendErr = errNoCheckpoint
	if err := f.host.callWorkflow(adapter.Call{Workflow: "build", Why: "needs a fix", Brief: adapter.Brief{Task: "fix it"}}); !errors.Is(err, errNoCheckpoint) {
		t.Fatalf("call with a failed pause: %v; want the pause error returned", err)
	}
	drivers["ops"].suspendErr = nil
	if err := f.host.callWorkflow(adapter.Call{Workflow: "build", Why: "needs a fix", Brief: adapter.Brief{Task: "fix it"}}); err != nil {
		t.Fatalf("second call: %v; want no call left pending", err)
	}
	f.inFront(t, "home>ops>build")
}

func TestARequestThatCannotPauseIsNoticedAndDoesNotStartTheWorkflow(t *testing.T) {
	drivers := fakeWorkflows(t, "ops", "build")
	log := &eventLog{}
	f := newFixture(t, func(opts *Options) {
		atHome(opts)
		opts.Events = log.sink
	})
	if err := f.host.Input(t.Context(), "/ops restart nginx", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops")
	drivers["ops"].suspendErr = errors.New("checkpoint not saved")
	if err := f.host.Input(t.Context(), "/build fix the config", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return !f.host.queue.Busy() }, "the request to be handled")
	log.find(t, "The Build workflow could not start: checkpoint not saved")
	if got := len(drivers["ops"].calls); got != 1 {
		t.Fatalf("ops was asked to suspend %d times; want once", got)
	}
	if got := f.stackNames(); got != "home>ops" {
		t.Fatalf("stack %s; want the request refused and ops still in front", got)
	}
	if briefs, _, _, _ := drivers["build"].record(); len(briefs) != 0 {
		t.Fatalf("build started from %+v; want no start", briefs)
	}
}

func TestAPopForARunNotInFrontLeavesTheStackAlone(t *testing.T) {
	fakeWorkflows(t, "ops", "build")
	f := newFixture(t, atHome)
	if err := f.host.Input(t.Context(), "/ops restart nginx", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops")
	if err := f.host.callWorkflow(adapter.Call{Workflow: "build", Why: "needs a fix", Brief: adapter.Brief{Task: "fix it"}}); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops>build")
	depth := len(f.host.stackFrames())
	stale := &adapter.Call{Workflow: "build"}
	if err := f.host.pop(t.Context(), depth, stale, adapter.Finished{Outcome: adapter.OutcomeDone}); err != nil {
		t.Fatal(err)
	}
	if got := f.stackNames(); got != "home>ops>build" {
		t.Fatalf("stack %s; want build still in front, since the run that handed back is not in front", got)
	}
}

func TestAWorkflowHandingBackWhileAnotherIsInFrontIsIgnored(t *testing.T) {
	drivers := fakeWorkflows(t, "ops", "build")
	f := newFixture(t, atHome)
	if err := f.host.Input(t.Context(), "/ops restart nginx", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops")
	if err := f.host.callWorkflow(adapter.Call{Workflow: "build", Why: "needs a fix", Brief: adapter.Brief{Task: "fix it"}}); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops>build")
	drivers["ops"].finish(adapter.Finished{Outcome: adapter.OutcomeDone, Report: "late report from ops"})
	testkit.WaitFor(t, 5*time.Second, func() bool { return !f.host.queue.Busy() }, "the queue to settle")
	if got := f.stackNames(); got != "home>ops>build" {
		t.Fatalf("stack %s; want build still in front after ops handed back out of turn", got)
	}
	if _, _, returns, _ := drivers["ops"].record(); len(returns) != 0 {
		t.Fatalf("ops carried on %d times; want no return to ops while build runs", len(returns))
	}
}

func TestAHandBackFromTheRunInFrontIsStillRecordedAfterAnIgnoredOne(t *testing.T) {
	drivers := fakeWorkflows(t, "ops", "build")
	f := newFixture(t, atHome)
	if err := f.host.Input(t.Context(), "/ops restart nginx", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops")
	if err := f.host.callWorkflow(adapter.Call{Workflow: "build", Why: "needs a fix", Brief: adapter.Brief{Task: "fix it"}}); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops>build")
	drivers["ops"].finish(adapter.Finished{Outcome: adapter.OutcomeDone, Report: "late report from ops"})
	drivers["build"].finish(adapter.Finished{Outcome: adapter.OutcomeDone, Report: "The loader is fixed."})
	f.inFront(t, "home>ops")
	_, _, returns, _ := drivers["ops"].record()
	if len(returns) != 1 || returns[0].Result == nil || returns[0].Result.Report != "The loader is fixed." {
		t.Fatalf("ops returns = %+v; want build's report once", returns)
	}
}

func TestAHandBackFromAStoppedRunDoesNotEndANewRunOfTheSameType(t *testing.T) {
	drivers := fakeWorkflows(t, "ops", "build")
	f := newFixture(t, atHome)
	if err := f.host.Input(t.Context(), "/ops restart nginx", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops")
	oldFinish := drivers["ops"].finish
	if err := f.host.Input(t.Context(), "/stop", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home")
	if err := f.host.Input(t.Context(), "/ops restart nginx", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops")
	oldFinish(adapter.Finished{Outcome: adapter.OutcomeDone, Report: "late report from the stopped ops run"})
	testkit.WaitFor(t, 5*time.Second, func() bool { return !f.host.queue.Busy() }, "the queue to settle")
	f.inFront(t, "home>ops")
	if _, _, returns, _ := drivers["ops"].record(); len(returns) != 0 {
		t.Fatalf("ops carried on %d times; want the new run left in front", len(returns))
	}
	drivers["ops"].finish(adapter.Finished{Outcome: adapter.OutcomeDone, Report: "The new ops run is done."})
	f.inFront(t, "home")
}

func TestAHandBackQueuedBehindAStopDoesNotEndTheWorkflowThatReplacesIt(t *testing.T) {
	drivers := fakeWorkflows(t, "ops", "build")
	f := newFixture(t, atHome)
	if err := f.host.Input(t.Context(), "/ops restart nginx", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops")
	build, err := f.host.LookupType("build")
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	f.host.enqueue(conversation.Item{Do: func(context.Context) error { <-release; return nil }})
	f.host.enqueue(conversation.Item{Do: f.host.stopAll})
	f.host.requestWorkflow(build, "fix the config")
	drivers["ops"].finish(adapter.Finished{Outcome: adapter.OutcomeDone, Report: "ops is done"})
	close(release)
	f.inFront(t, "home>build")
}

// /stop ends the workflow in front and its caller carries on; /stop all
// ends them all, and home has the conversation.
func TestStopEndsOneWorkflowAndStopAllEndsThemAll(t *testing.T) {
	drivers := fakeWorkflows(t, "ops", "build", "kube")
	f := newFixture(t, atHome)
	if err := f.host.Input(t.Context(), "/ops restart nginx", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops")
	if err := f.host.Input(t.Context(), "/build fix the config", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops>build")
	if err := f.host.Input(t.Context(), "/stop", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops")
	_, _, returns, _ := drivers["ops"].record()
	if len(returns) != 1 || returns[0].Result.Outcome != adapter.OutcomeStopped || returns[0].Call.Why != whyUser {
		t.Fatalf("ops carried on with %+v", returns)
	}
	if _, _, _, stopped := drivers["build"].record(); stopped != 1 {
		t.Fatalf("build stopped %d times", stopped)
	}
	if err := f.host.Input(t.Context(), "/kube look at the pods", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops>kube")
	if err := f.host.Input(t.Context(), "/stop all", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home")
	if _, _, returns, _ := drivers["ops"].record(); len(returns) != 1 {
		t.Fatalf("ops carried on in between: %+v", returns)
	}
	if open := f.host.stack.log.Stack(); len(open) != 0 {
		t.Fatalf("runs left open: %+v", open)
	}
}

// After a restart the stack comes back from the transcript, the last
// workflow called in front.
func TestTheStackComesBackFromTheTranscript(t *testing.T) {
	fakeWorkflows(t, "ops", "build")
	items := []transcript.Item{
		{Kind: transcript.Asked, Text: "fix and redeploy"},
		{Kind: transcript.Started, Workflow: "ops", RunID: "ops-1", Text: "fix and redeploy"},
		{Kind: transcript.Paused, Workflow: "ops", RunID: "ops-1", Called: "build"},
		{Kind: transcript.Started, Workflow: "build", RunID: "build-1", By: "ops-1", Why: "needs a fix", Text: "fix the loader"},
	}
	f := newFixture(t, func(opts *Options) {
		atHome(opts)
		opts.Resume = &HostResume{transcript: items}
	})
	if got := f.stackNames(); got != "home>ops>build" || f.front() != "build" || f.host.workflowRun() != "build-1" {
		t.Fatalf("stack %s, in front %s", got, f.front())
	}
}

func TestARestoredRunKeepsItsArgsAndItsSnapshot(t *testing.T) {
	fakeWorkflows(t, "ops", "build")
	before := changes.Snapshot{Head: "abc123", Prints: map[string]string{"loader.go": "h1"}}
	items := []transcript.Item{
		{Kind: transcript.Started, Workflow: "ops", RunID: "ops-1", Text: "fix and redeploy", Args: json.RawMessage(`{"target":"web1"}`)},
		{Kind: transcript.Paused, Workflow: "ops", RunID: "ops-1", Called: "build", Why: "needs a fix"},
		{Kind: transcript.Started, Workflow: "build", RunID: "build-1", By: "ops-1", Why: "needs a fix", Text: "fix the loader", Args: json.RawMessage(`{"file":"loader.go"}`), Before: &before},
	}
	f := newFixture(t, func(opts *Options) {
		atHome(opts)
		opts.Resume = &HostResume{transcript: items}
	})
	frames := f.host.stack.frames
	if len(frames) != 3 || string(frames[2].call.Brief.Args) != `{"file":"loader.go"}` || frames[2].before == nil {
		t.Fatalf("frames = %+v; want build's args and its snapshot back", frames)
	}
	if frames[2].before.Head != "abc123" || frames[2].before.Prints["loader.go"] != "h1" {
		t.Fatalf("restored snapshot = %+v; want the head and the file prints it was saved with", frames[2].before)
	}
	if string(frames[1].call.Brief.Args) != `{"target":"web1"}` {
		t.Fatalf("ops args = %s; want the args it started with", frames[1].call.Brief.Args)
	}
}

func TestAResumedCallerFinishesItsOwnRunAndReturnsToHome(t *testing.T) {
	drivers := fakeWorkflows(t, "ops", "build")
	f := newFixture(t, atHome)
	if err := f.host.Input(t.Context(), "/ops fix the crash on empty config", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops")
	if err := f.host.callWorkflow(adapter.Call{Workflow: "build", Why: "the loader needs a fix", Brief: adapter.Brief{Task: "make the loader accept an empty config"}}); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops>build")
	f.host.workflowFinished(adapter.Finished{Outcome: adapter.OutcomeDone, Report: "The loader accepts an empty config."})
	f.inFront(t, "home>ops")
	drivers["ops"].finish(adapter.Finished{Outcome: adapter.OutcomeDone, Report: "done"})
	f.inFront(t, "home")
}

func TestARestoredCalleeEndingReturnsToItsRestoredCaller(t *testing.T) {
	drivers := fakeWorkflows(t, "ops", "build")
	items := []transcript.Item{
		{Kind: transcript.Asked, Text: "fix and redeploy"},
		{Kind: transcript.Started, Workflow: "ops", RunID: "ops-1", Text: "fix and redeploy"},
		{Kind: transcript.Paused, Workflow: "ops", RunID: "ops-1", Called: "build"},
		{Kind: transcript.Started, Workflow: "build", RunID: "build-1", By: "ops-1", Why: "needs a fix", Text: "fix the loader"},
	}
	f := newFixture(t, func(opts *Options) {
		atHome(opts)
		opts.Resume = &HostResume{transcript: items}
	})
	f.inFront(t, "home>ops>build")
	drivers["build"].finish(adapter.Finished{Workflow: "build", RunID: "private", Outcome: adapter.OutcomeDone, Report: "done"})
	f.inFront(t, "home>ops")
	if open := f.host.stack.log.Stack(); len(open) != 1 || open[0].RunID != "ops-1" {
		t.Fatalf("after return: %+v", open)
	}

}

// A call the daemon stopped before it started is the caller's to make
// again: the caller carries on, told so.
func TestACallLostInARestartIsMadeAgain(t *testing.T) {
	drivers := fakeWorkflows(t, "ops", "build")
	items := []transcript.Item{
		{Kind: transcript.Started, Workflow: "ops", RunID: "ops-1", Text: "fix and redeploy"},
		{Kind: transcript.Paused, Workflow: "ops", RunID: "ops-1", Called: "build", Why: "needs a fix", Text: "Systems worked on: web1."},
	}
	f := newFixture(t, func(opts *Options) {
		atHome(opts)
		opts.Resume = &HostResume{transcript: items}
	})
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { _, _, returns, _ := drivers["ops"].record(); return len(returns) == 1 }, "ops to carry on")
	_, _, returns, _ := drivers["ops"].record()
	ret := returns[0]
	if !ret.Interrupted || ret.Call == nil || ret.Call.Workflow != "build" || ret.Result != nil || ret.Checkpoint != "Systems worked on: web1." || ret.Brief.Task != "fix and redeploy" {
		t.Fatalf("return = %+v", ret)
	}
	if !strings.Contains(ret.Text(), "call it again") {
		t.Fatalf("the return does not say the call was lost:\n%s", ret.Text())
	}
}

// The update that puts a called workflow in front carries the stack with it
// on top.
func TestTheWorkflowUpdateCarriesTheStackWithTheCallee(t *testing.T) {
	fakeWorkflows(t, "ops", "build")
	var mu sync.Mutex
	var updates []WorkflowInfo
	f := newFixture(t, func(opts *Options) {
		atHome(opts)
		opts.Events = func(event HostEvent) {
			if info, ok := event.Data.(WorkflowInfo); ok && event.Type == EventWorkflowUpdate {
				mu.Lock()
				updates = append(updates, info)
				mu.Unlock()
			}
		}
	})
	if err := f.host.Input(t.Context(), "/ops fix the crash", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops")
	if err := f.host.callWorkflow(adapter.Call{Workflow: "build", Why: "needs a fix", Brief: adapter.Brief{Task: "fix it"}}); err != nil {
		t.Fatal(err)
	}
	f.inFront(t, "home>ops>build")
	mu.Lock()
	defer mu.Unlock()
	for _, info := range updates {
		if top := info.Stack[len(info.Stack)-1].Workflow; top != info.Name {
			t.Errorf("%s in front with %s on top of the stack", info.Name, top)
		}
	}
}
