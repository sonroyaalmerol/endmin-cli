package core

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/routing"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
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
			Prompt:      prompt.New("test/"+name, opsPrompt).Text(),
			Describe:    func(spec.ModelConfig) adapter.Description { return adapter.Description{} },
			New:         func(adapter.Deps) (adapter.Driver, error) { return driver, nil },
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
	f.host.workflowFinished(adapter.Finished{Outcome: adapter.OutcomeDone, Report: "The loader accepts an empty config."})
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
