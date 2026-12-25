package core

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/home"
)

const opsPrompt = "You run the ops workflow."

// opsDriver is a second workflow type for the tests of home. It records
// the prompts it is given and handles them itself, so no agent turn runs.
type opsDriver struct {
	mu         sync.Mutex
	inputs     []string
	started    int
	briefs     []adapter.Brief
	stopped    int
	calls      []adapter.Call
	returns    []adapter.Return
	startErr   error
	suspendErr error
	finish     func(adapter.Finished)
}

func (d *opsDriver) OnToolCall(context.Context, adapter.ToolCallEvent) (*adapter.Block, map[string]any) {
	return nil, nil
}
func (d *opsDriver) OnUsage(context.Context, adapter.UsageEvent)          {}
func (d *opsDriver) OnAgentSettled(context.Context, adapter.SettledEvent) {}
func (d *opsDriver) OnInput(_ context.Context, ev adapter.InputEvent) adapter.InputResult {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inputs = append(d.inputs, ev.Text)
	return adapter.InputResult{Action: adapter.InputHandled}
}
func (d *opsDriver) OnResume(context.Context, adapter.ResumeEvent) bool { return false }
func (d *opsDriver) OnSessionStart(context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.started++
}
func (d *opsDriver) OnSessionReplaced(context.Context, string) {}
func (d *opsDriver) Start(_ context.Context, brief adapter.Brief) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.startErr != nil {
		return d.startErr
	}
	d.briefs = append(d.briefs, brief)
	return nil
}
func (d *opsDriver) Suspend(_ context.Context, call adapter.Call) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, call)
	if d.suspendErr != nil {
		return "", d.suspendErr
	}
	return "ops checkpoint", nil
}
func (d *opsDriver) Resume(_ context.Context, ret adapter.Return) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.returns = append(d.returns, ret)
	return nil
}
func (d *opsDriver) Stop(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopped++
	return nil
}
func (d *opsDriver) Changed(context.Context, adapter.ToolCallEvent, []string) ([]string, string) {
	return nil, ""
}
func (d *opsDriver) ContainsVirtual(string) bool        { return false }
func (d *opsDriver) RunFiles() (string, fs.FS)          { return "", nil }
func (d *opsDriver) ReadVirtual(string) ([]byte, error) { return nil, nil }
func (d *opsDriver) Describe() adapter.Description      { return adapter.Description{} }
func (d *opsDriver) Execute(context.Context, string, string, json.RawMessage, adapter.Update) (adapter.ToolResult, error) {
	return adapter.ToolResult{}, nil
}
func (d *opsDriver) RunCommand(context.Context, string, string) error { return nil }
func (d *opsDriver) Close() error                                     { return nil }

func (d *opsDriver) snapshot() ([]string, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.inputs...), d.started
}

// withOpsType replaces the ops workflow type with a fake for one test and
// returns the driver the host builds for it.
func withOpsType(t *testing.T) *opsDriver {
	t.Helper()
	driver := &opsDriver{}
	saved := builtinTypes
	workflows := []adapter.Type{coding.Type(), {
		Name:        "ops",
		Title:       "Ops",
		Lead:        spec.OpsOrchestrator,
		Description: "Operating servers and services.",
		Prompt:      prompt.New("test/ops", opsPrompt).Text(),
		Describe:    func(spec.ModelConfig) adapter.Description { return adapter.Description{} },
		New:         func(adapter.Deps) (adapter.Driver, error) { return driver, nil },
	}}
	builtinTypes = append([]adapter.Type{home.Type(workflows)}, workflows...)
	t.Cleanup(func() { builtinTypes = saved })
	return driver
}

func atHome(opts *Options) { opts.WorkflowType, opts.TypeChosen = "", false }

func shipping(t *testing.T, cwd string) {
	t.Helper()
	for name, text := range map[string]string{
		"Dockerfile":                "FROM scratch\n",
		"deploy/api.yaml":           "apiVersion: apps/v1\nkind: Deployment\n",
		"deploy/notes.yaml":         "just: yaml\n",
		"node_modules/x/Dockerfile": "FROM x\n",
	} {
		full := filepath.Join(cwd, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func lastSystemPrompt(f *hostFixture) string {
	sessions := f.fake.NewSessions()
	return sessions[len(sessions)-1].Meta.Antigravity.SystemPrompt.Append
}

func (f *hostFixture) kinds() []string {
	var kinds []string
	for _, item := range f.host.stack.log.Items() {
		kinds = append(kinds, string(item.Kind))
	}
	return kinds
}

// A question is home's to answer: no workflow starts, and the transcript
// keeps what was asked and answered.
func TestAQuestionIsAnsweredAtHome(t *testing.T) {
	fake := testkit.NewACPHost()
	fake.SetScript(testkit.Script{MessageChunks: []string{"It retries without backing off."}})
	f := newFixtureWith(t, fake, atHome)
	if got := f.host.driver.TypeName(); got != TypeHome {
		t.Fatalf("in front = %q, want home", got)
	}
	if err := f.host.Start("what do you think of the retry design?"); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return len(f.fake.Prompts()) == 1 && f.host.IsIdle() }, "the answer")
	testkit.WaitFor(t, 5*time.Second, func() bool { return len(f.kinds()) == 2 }, "the answer in the transcript")
	if kinds := strings.Join(f.kinds(), ","); kinds != "asked,answered" || f.host.driver.TypeName() != TypeHome {
		t.Fatalf("transcript %s, in front %s", kinds, f.host.driver.TypeName())
	}
}

// /ops starts the workflow with the task and the project, and its end
// gives the conversation back to home, whose new session knows the report.
func TestAWorkflowRunsInFrontAndHandsBack(t *testing.T) {
	driver := withOpsType(t)
	f := newFixture(t, atHome)
	cwd := f.host.opts.Cwd
	shipping(t, cwd)
	if err := f.host.Input(t.Context(), "/ops deploy the api", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return f.host.driver.TypeName() == "ops" && len(f.kinds()) == 2 }, "ops in front")
	driver.mu.Lock()
	brief := driver.briefs[0]
	driver.mu.Unlock()
	if brief.Task != "deploy the api" {
		t.Fatalf("brief = %+v", brief)
	}
	for _, want := range []string{"Project: " + cwd, "Dockerfile", "deploy/api.yaml"} {
		if !strings.Contains(brief.Project, want) {
			t.Fatalf("the brief's project lacks %q:\n%s", want, brief.Project)
		}
	}
	if strings.Contains(brief.Project, "notes.yaml") || strings.Contains(brief.Project, "node_modules") {
		t.Fatalf("the project names files that do not ship it:\n%s", brief.Project)
	}

	if err := f.host.Input(t.Context(), "use the staging cluster", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { inputs, _ := driver.snapshot(); return len(inputs) == 1 }, "the message to reach ops")

	f.host.workflowFinished(adapter.Finished{Workflow: "ops", Outcome: adapter.OutcomeDone, Report: "Deployed api v2 to staging."})
	testkit.WaitFor(t, 5*time.Second, func() bool {
		return f.host.homeInFront() && strings.Contains(lastSystemPrompt(f), "<conversation>")
	}, "home in front again, in a new session")
	if kinds := strings.Join(f.kinds(), ","); kinds != "asked,started,steered,ended" {
		t.Fatalf("transcript = %s", kinds)
	}
	if prompt := lastSystemPrompt(f); !strings.Contains(prompt, "Deployed api v2 to staging.") || !strings.Contains(prompt, "<conversation>") {
		t.Fatalf("home's new session does not know how the run ended:\n%s", prompt)
	}
}

// /stop ends the workflow in front, which stops its own work first.
func TestStopEndsTheWorkflowInFront(t *testing.T) {
	driver := withOpsType(t)
	f := newFixture(t, atHome)
	if err := f.host.Input(t.Context(), "/ops restart nginx", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return f.host.driver.TypeName() == "ops" }, "ops in front")
	if err := f.host.Input(t.Context(), "/stop", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return f.host.homeInFront() }, "home in front again")
	driver.mu.Lock()
	stopped := driver.stopped
	driver.mu.Unlock()
	items := f.host.stack.log.Items()
	if last := items[len(items)-1]; stopped != 1 || last.Kind != transcript.Ended || last.Outcome != string(adapter.OutcomeStopped) {
		t.Fatalf("stopped %d times, last item %+v", stopped, last)
	}
}

// A run that ended is handed whole to the next workflow that names it, and
// a message that points back at it is flagged for home's model.
func TestAFinishedRunCarriesIntoTheNextOne(t *testing.T) {
	driver := withOpsType(t)
	f := newFixture(t, atHome)
	f.host.stack.log.Add(transcript.Item{Kind: transcript.Ended, Workflow: "coding", RunID: "run-abc", Outcome: "done", Text: "## Findings\nThe retry loop never backs off.", Value: json.RawMessage(`{"remaining":["retry the push"]}`), Checks: []adapter.Check{{Command: "go test ./...", Passed: true}}})
	f.host.recordInput("ok go ahead and implement all that")
	if notes := f.host.takeNotes(); !strings.Contains(notes, "run-abc") {
		t.Fatalf("no note points at the run: %q", notes)
	}
	if err := f.host.callWorkflow(adapter.Call{Workflow: "ops", Brief: adapter.Brief{Task: "apply the fix", From: "run-nope"}}); err == nil || !strings.Contains(err.Error(), "run-abc") {
		t.Fatalf("an unknown run must be refused with the runs that ended: %v", err)
	}
	if err := f.host.callWorkflow(adapter.Call{Workflow: "ops", Brief: adapter.Brief{Task: "apply the fix", From: "run-abc"}}); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { driver.mu.Lock(); defer driver.mu.Unlock(); return len(driver.briefs) == 1 }, "ops to start")
	driver.mu.Lock()
	prior := driver.briefs[0].Prior
	driver.mu.Unlock()
	if prior == nil || prior.Report != "## Findings\nThe retry loop never backs off." || prior.Workflow != "coding" {
		t.Fatalf("prior = %+v", prior)
	}
	if string(prior.Value) != `{"remaining":["retry the push"]}` || len(prior.Checks) != 1 || prior.Checks[0].Command != "go test ./..." {
		t.Fatalf("prior value and checks = %s, %+v; want the run's value and checks carried into the brief", prior.Value, prior.Checks)
	}
	if err := f.host.callWorkflow(adapter.Call{Workflow: "ops", Brief: adapter.Brief{Task: "another"}}); err == nil {
		t.Fatal("a second workflow must wait for the first to end")
	}
}

// selectAnswerer answers every select request with the option that starts
// with prefix, and records the titles it was shown.
type selectAnswerer struct {
	mu     sync.Mutex
	host   *Host
	prefix string
	titles []string
}

func (a *selectAnswerer) sink(event HostEvent) {
	request, ok := event.Data.(uiRequest)
	if event.Type != EventUIRequest || !ok || request.Kind != "select" {
		return
	}
	a.mu.Lock()
	a.titles = append(a.titles, request.Title)
	host, prefix := a.host, a.prefix
	a.mu.Unlock()
	for _, option := range request.Options {
		if strings.HasPrefix(option, prefix) {
			if err := host.RespondUI(request.RequestID, option, true); err != nil {
				panic(err)
			}
			return
		}
	}
}

func (a *selectAnswerer) shown() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.titles...)
}

// Home runs on home's pool and a workflow on its orchestrator's; a model
// pinned at home stays home's, and is home's again after the run.
func TestEachSessionInFrontRunsOnItsOwnPool(t *testing.T) {
	withOpsType(t)
	f := newFixture(t, func(opts *Options) {
		atHome(opts)
		opts.Models.Roles = map[spec.Role][]string{spec.Home: {"zai/home"}, spec.OpsOrchestrator: {"zai/ops"}}
	})
	f.host.sess.setPin("zai/pinned")
	if got := f.host.leadList(); strings.Join(got, ",") != "zai/pinned,zai/home" || f.host.modelStatus().Role != "home" {
		t.Fatalf("at home: %v, %+v", got, f.host.modelStatus())
	}
	if err := f.host.Input(t.Context(), "/ops restart nginx", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return f.host.driver.TypeName() == "ops" }, "ops in front")
	status := f.host.modelStatus()
	if got := f.host.leadList(); strings.Join(got, ",") != "zai/ops" || status.Role != string(spec.OpsOrchestrator) || status.Leader != "Ops orchestrator" {
		t.Fatalf("in ops: %v, %+v", got, status)
	}
	f.host.workflowFinished(adapter.Finished{Workflow: "ops", Outcome: adapter.OutcomeDone, Report: "done"})
	testkit.WaitFor(t, 5*time.Second, f.host.homeInFront, "home in front again")
	if got := f.host.leadList(); strings.Join(got, ",") != "zai/pinned,zai/home" {
		t.Fatalf("back home: %v", got)
	}
}
