package engine_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

type decider struct {
	calls    int
	requests []ports.CompleteRequest
}

func verdictReply(body string) func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error) {
	return func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error) {
		return ports.CompleteResponse{StopReason: "stop", Content: []ports.ContentBlock{{Type: "text", Text: body}}}, nil
	}
}

func (e *env) routed(primary *modelconfig.PrimaryRouter, reply func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error)) *decider {
	return e.routedWith("zai/glm-5.3-flash", primary, reply)
}

func (e *env) routedWith(model string, primary *modelconfig.PrimaryRouter, reply func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error)) *decider {
	e.t.Helper()
	if primary == nil {
		primary = &modelconfig.PrimaryRouter{Enabled: true}
	}
	d := &decider{}
	e.fake.CompleteFn = func(ctx context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		d.calls++
		d.requests = append(d.requests, req)
		return reply(ctx, req)
	}
	cfg := modelconfig.Config{}
	cfg.Router = &modelconfig.Router{Enabled: true, Decider: model, Primary: primary}
	e.engine = engine.New(e.fake, e.runner, availability.DefaultDoer(), engine.Config{AgentDir: e.agentDir, Endpoints: e.endpoints, Models: e.withLLM(cfg)})
	return d
}

func (e *env) passthrough(ev engine.InputEvent) {
	e.t.Helper()
	if res := e.engine.OnInput(e.ctx, ev); res != (engine.InputResult{}) {
		e.t.Fatalf("OnInput(%q) = %+v, want pass-through", ev.Text, res)
	}
}

func expectInput(t *testing.T, got, want engine.InputResult) {
	t.Helper()
	if got.Action != want.Action || got.Text != want.Text || (got.SendAfter == nil) != (want.SendAfter == nil) || (got.SendAfter != nil && *got.SendAfter != *want.SendAfter) {
		t.Fatalf("OnInput = %+v, want %+v", got, want)
	}
}

func (e *env) expectNoSetModel() {
	e.t.Helper()
	if len(e.fake.SetModels) != 0 {
		e.t.Fatalf("routing must never switch the primary model: %v", e.fake.SetModels)
	}
	if cur := e.fake.Current(); cur == nil || *cur != (ports.Current{Provider: "zai", ID: "glm-5.4"}) {
		e.t.Fatalf("current model = %+v, want the operator's zai/glm-5.4", cur)
	}
}

func TestRouter_PrimaryDisabledNeverCallsTheDecider(t *testing.T) {
	e := newEnv(t)
	plain := &decider{}
	e.fake.CompleteFn = func(ctx context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		plain.calls++
		return verdictReply(`{"f":0.1,"s":"e","sp":0.9}`)(ctx, req)
	}
	e.engine.OnSessionStart(e.ctx)
	if res := e.engine.OnInput(e.ctx, engine.InputEvent{Text: startPrompt, Source: "interactive"}); res.Action != engine.InputHandled || res.SendAfter == nil || res.SendAfter.Text != "/workflow" {
		t.Fatalf("without a router block the regex path must start Research: %+v", res)
	}
	if plain.calls != 0 {
		t.Fatalf("decider calls = %d, want 0", plain.calls)
	}

	for _, cfg := range map[string]*modelconfig.Router{
		"router without primary":          {Enabled: true, Decider: "zai/glm-5.3-flash"},
		"router with primary off":         {Enabled: true, Decider: "zai/glm-5.3-flash", Primary: &modelconfig.PrimaryRouter{}},
		"disabled router with on primary": {Decider: "zai/glm-5.3-flash", Primary: &modelconfig.PrimaryRouter{Enabled: true}},
	} {
		models := modelconfig.Config{}
		models.Router = cfg
		e.engine = engine.New(e.fake, e.runner, availability.DefaultDoer(), engine.Config{AgentDir: e.agentDir, Endpoints: e.endpoints, Models: e.withLLM(models)})
		e.passthrough(engine.InputEvent{Text: "Map how the quota prober tracks utilization across the shared providers", Source: "interactive"})
	}
	if plain.calls != 0 {
		t.Fatalf("decider calls = %d, want 0 while the primary router is disabled", plain.calls)
	}
	e.expectNoSetModel()
}

func TestRouter_JumpFromInputStartsTheTargetStage(t *testing.T) {
	e := newEnv(t)
	replies := map[string]string{
		"approach B":   `{"f":0.1,"s":"e","sp":0.9}`,
		"quota prober": `{"f":0.05,"s":"r","sp":0.95}`,
	}
	d := e.routed(nil, func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		for key, body := range replies {
			if strings.Contains(req.Messages[0].Content, key) {
				return verdictReply(body)(nil, req)
			}
		}
		return ports.CompleteResponse{}, fmt.Errorf("unexpected prompt %q", req.Messages[0].Content)
	})
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StagePlan)
	if d.calls != 0 {
		t.Fatalf("starting stages must not consult the decider: %d calls", d.calls)
	}

	prompt := "Apply approach B: change the retry delay to 45 seconds and update the scheduler tests"
	before := len(e.messages())
	want := engine.InputResult{Action: engine.InputHandled, SendAfter: &ports.SendSpec{Text: "/workflow-next --auto", Opts: ports.SendOpts{ExpandTemplates: true}}}
	expectInput(t, e.engine.OnInput(e.ctx, engine.InputEvent{Text: prompt, Source: "interactive"}), want)
	e.expectNotify("info", "router: switching to Execute for this prompt.")
	if len(e.messages()) != before {
		t.Fatalf("the advance must be deferred until the handler returns: %+v", e.messages()[before:])
	}
	if st := e.readState(id); st.Jump == nil || *st.Jump != workflow.StageExecute || st.Stage != workflow.StagePlan || st.Outcome != "" {
		t.Fatalf("state after the routed jump = %+v, want a pending jump to Execute without a handoff", st)
	}
	if got := e.readFile(e.store.ArtifactPath(id, workflow.StagePlan)); got != prompt+"\n" {
		t.Fatalf("plan.md seed = %q, want the prompt as the brief", got)
	}
	if _, err := e.store.Stat(e.store.ArtifactPath(id, workflow.StageExecute)); !os.IsNotExist(err) {
		t.Fatalf("no handoff file may be needed: %v", err)
	}
	if d.calls != 1 {
		t.Fatalf("decider calls = %d, want 1", d.calls)
	}
	if req := d.requests[0]; req.Model != (ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"}) || req.MaxTokens != 30 || req.CacheRetention != "short" || len(req.SystemPrompt) > 900 || req.Messages[0].Content != prompt {
		t.Fatalf("decider request = %+v", req)
	}

	must(t, e.engine.RunCommand(e.ctx, "workflow-next", "--auto"))
	e.expectNotify("info", "Switching to Execute as requested.")
	st := e.readState(id)
	if st.Stage != workflow.StageExecute || st.Jump != nil || st.Outcome != "" || st.Paused {
		t.Fatalf("state after the jump = %+v", st)
	}
	marker := e.marker()
	if marker.ID != id || marker.Stage != workflow.StageExecute || marker.Primary == nil || *marker.Primary != (ports.Current{Provider: "zai", ID: "glm-5.4"}) {
		t.Fatalf("marker = %+v, want Execute for the operator's model", marker)
	}
	e.beginStage()
	e.expectStatus("Endmin " + id + ": Execute")
	e.expectActive("read", "bash", "edit", "write", "workflow_control", "workflow_handoff", "discover_worker", "implement_worker")
	if kickoff := e.lastMessage(); !strings.HasPrefix(kickoff.Text, "Endmin Execute ("+id+"). ") || !strings.Contains(kickoff.Text, "previous handoff: "+e.store.ArtifactPath(id, workflow.StagePlan)) {
		t.Fatalf("kickoff = %q", kickoff.Text)
	}
	e.expectNoSetModel()

	expectInput(t, e.engine.OnInput(e.ctx, engine.InputEvent{Text: "Redo the research with a focus on the quota prober's retry behaviour", Source: "interactive"}), want)
	if d.calls != 2 {
		t.Fatalf("decider calls = %d, want 2", d.calls)
	}
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "overrides.md")); got != "- (redo Research) Redo the research with a focus on the quota prober's retry behaviour\n" {
		t.Fatalf("overrides.md = %q", got)
	}
	must(t, e.engine.RunCommand(e.ctx, "workflow-next", "--auto"))
	e.beginStage()
	if marker := e.marker(); marker.Stage != workflow.StageResearch || marker.Primary == nil || marker.Primary.ID != "glm-5.4" {
		t.Fatalf("marker after the jump back = %+v", marker)
	}
	e.expectNoSetModel()
}

func TestRouter_StartsAtTheRoutedStage(t *testing.T) {
	t.Run("research", func(t *testing.T) {
		e := newEnv(t)
		d := e.routed(nil, verdictReply(`{"f":0.1,"s":"r","sp":0.75}`))
		e.engine.OnSessionStart(e.ctx)
		prompt := "Map how the quota prober tracks utilization across the shared providers"
		expectInput(t, e.engine.OnInput(e.ctx, engine.InputEvent{Text: prompt, Source: "interactive"}), engine.InputResult{Action: engine.InputHandled, SendAfter: &ports.SendSpec{Text: "/workflow", Opts: ports.SendOpts{ExpandTemplates: true}}})
		e.expectNotify("info", "router: opening a fresh Research session for this prompt.")
		if d.calls != 1 || len(e.messages()) != 0 {
			t.Fatalf("calls = %d, messages = %+v", d.calls, e.messages())
		}
		e.passthrough(engine.InputEvent{Text: "Another task while the first is queued", Source: "interactive"})
		if d.calls != 1 {
			t.Fatalf("a queued task must block the decider: %d calls", d.calls)
		}
		must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
		id := e.runID()
		if got := e.readFile(filepath.Join(e.store.RunDir(id), "task.md")); got != prompt+"\n" {
			t.Fatalf("task.md = %q", got)
		}
		e.beginStage()
		if marker := e.marker(); marker.ID != id || marker.Stage != workflow.StageResearch || marker.Primary == nil || marker.Primary.ID != "glm-5.4" {
			t.Fatalf("marker = %+v", marker)
		}
		e.expectNoSetModel()
	})
	t.Run("design with seeded context", func(t *testing.T) {
		e := newEnv(t)
		d := e.routed(nil, verdictReply(`{"f":0.1,"s":"design","sp":0.9}`))
		e.engine.OnSessionStart(e.ctx)
		prompt := "Design a plugin system for the loader so extensions can register tools"
		expectInput(t, e.engine.OnInput(e.ctx, engine.InputEvent{Text: prompt, Source: "interactive"}), engine.InputResult{Action: engine.InputHandled, SendAfter: &ports.SendSpec{Text: "/workflow", Opts: ports.SendOpts{ExpandTemplates: true}}})
		e.expectNotify("info", "router: opening a fresh Design session for this prompt.")
		must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
		id := e.runID()
		if got := e.readFile(e.store.ArtifactPath(id, workflow.StageResearch)); got != engine.RoutedContext+"\n" {
			t.Fatalf("research.md seed = %q, want the routed context", got)
		}
		if got := e.readFile(filepath.Join(e.store.RunDir(id), "task.md")); got != prompt+"\n" {
			t.Fatalf("task.md = %q", got)
		}
		e.beginStage()
		e.expectStatus("Endmin " + id + ": Design")
		if marker := e.marker(); marker.Stage != workflow.StageDesign || marker.Primary == nil || marker.Primary.ID != "glm-5.4" {
			t.Fatalf("marker = %+v", marker)
		}
		if kickoff := e.lastMessage(); !strings.Contains(kickoff.Text, "previous handoff: "+e.store.ArtifactPath(id, workflow.StageResearch)) {
			t.Fatalf("kickoff = %q", kickoff.Text)
		}
		if d.calls != 1 {
			t.Fatalf("decider calls = %d, want 1", d.calls)
		}
		e.expectNoSetModel()
	})
	t.Run("execute without findings starts at research", func(t *testing.T) {
		e := newEnv(t)
		d := e.routed(nil, verdictReply(`{"f":0.1,"s":"e","sp":0.9}`))
		e.engine.OnSessionStart(e.ctx)
		prompt := "Fix the retry delays across the shared scheduler providers"
		expectInput(t, e.engine.OnInput(e.ctx, engine.InputEvent{Text: prompt, Source: "interactive"}), engine.InputResult{Action: engine.InputHandled, SendAfter: &ports.SendSpec{Text: "/workflow", Opts: ports.SendOpts{ExpandTemplates: true}}})
		e.expectNotify("info", "router: opening a fresh Research session for this prompt.")
		if d.calls != 1 {
			t.Fatalf("decider calls = %d, want 1", d.calls)
		}
		must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
		id := e.runID()
		if got := e.readFile(filepath.Join(e.store.RunDir(id), "task.md")); got != prompt+"\n" {
			t.Fatalf("task.md = %q", got)
		}
		e.beginStage()
		e.expectStatus("Endmin " + id + ": Research")
		if marker := e.marker(); marker.ID != id || marker.Stage != workflow.StageResearch || marker.Primary == nil || marker.Primary.ID != "glm-5.4" {
			t.Fatalf("marker = %+v", marker)
		}
		e.expectNoSetModel()
	})
	t.Run("plan without findings starts at research", func(t *testing.T) {
		e := newEnv(t)
		d := e.routed(nil, verdictReply(`{"f":0.1,"s":"p","sp":0.9}`))
		e.engine.OnSessionStart(e.ctx)
		prompt := "Wire the scheduler to the shared retry budget"
		expectInput(t, e.engine.OnInput(e.ctx, engine.InputEvent{Text: prompt, Source: "interactive"}), engine.InputResult{Action: engine.InputHandled, SendAfter: &ports.SendSpec{Text: "/workflow", Opts: ports.SendOpts{ExpandTemplates: true}}})
		e.expectNotify("info", "router: opening a fresh Research session for this prompt.")
		if d.calls != 1 {
			t.Fatalf("decider calls = %d, want 1", d.calls)
		}
		must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
		id := e.runID()
		if got := e.readFile(filepath.Join(e.store.RunDir(id), "task.md")); got != prompt+"\n" {
			t.Fatalf("task.md = %q", got)
		}
		e.beginStage()
		e.expectStatus("Endmin " + id + ": Research")
		if marker := e.marker(); marker.ID != id || marker.Stage != workflow.StageResearch || marker.Primary == nil || marker.Primary.ID != "glm-5.4" {
			t.Fatalf("marker = %+v", marker)
		}
		e.expectNoSetModel()
	})
	t.Run("follow-up execute starts at plan", func(t *testing.T) {
		e := newEnv(t)
		d := e.routed(nil, verdictReply(`{"f":0.1,"s":"e","sp":0.9}`))
		id := e.startResearch(startPrompt)
		e.advanceTo(workflow.StageExecute)
		e.receipt(id, "implement", e.store.ArtifactPath(id, workflow.StageExecute))
		e.handoff("# Executed", "done")
		e.nextAuto()
		e.fake.SetIdle(true)

		prompt := "Clear the leftover quota risks across the scheduler retry paths"
		expectInput(t, e.engine.OnInput(e.ctx, engine.InputEvent{Text: prompt, Source: "interactive"}), engine.InputResult{Action: engine.InputHandled, SendAfter: &ports.SendSpec{Text: "/workflow", Opts: ports.SendOpts{ExpandTemplates: true}}})
		e.expectNotify("info", "router: opening a fresh Plan session for this prompt.")
		if d.calls != 1 {
			t.Fatalf("decider calls = %d, want 1", d.calls)
		}
		must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
		runs := e.runIDs()
		if len(runs) != 2 {
			t.Fatalf("runs = %v, want a follow-up run", runs)
		}
		next := runs[0]
		if next == id {
			next = runs[1]
		}
		if got := e.readFile(e.store.ArtifactPath(next, workflow.StageDesign)); got != engine.RoutedFollowupContext+"\n" {
			t.Fatalf("design.md seed = %q, want the follow-up context", got)
		}
		if _, err := e.store.Stat(e.store.ArtifactPath(next, workflow.StagePlan)); !os.IsNotExist(err) {
			t.Fatalf("plan.md must not exist before Plan runs: err = %v", err)
		}
		if got := e.readFile(filepath.Join(e.store.RunDir(next), "prior.md")); got != handoffMarkdown(t, workflow.StageExecute, "# Executed")+"\n" {
			t.Fatalf("prior.md = %q", got)
		}
		e.beginStage()
		e.expectStatus("Endmin " + next + ": Plan")
		if marker := e.marker(); marker.ID != next || marker.Stage != workflow.StagePlan {
			t.Fatalf("marker = %+v, want Plan", marker)
		}
		e.expectNoSetModel()
	})
	t.Run("follow-up design keeps the routed stage", func(t *testing.T) {
		e := newEnv(t)
		d := e.routedWith("zai/glm-5.3-flash-followup-design", nil, verdictReply(`{"f":0.1,"s":"d","sp":0.9}`))
		id := e.startResearch(startPrompt)
		e.advanceTo(workflow.StageExecute)
		e.receipt(id, "implement", e.store.ArtifactPath(id, workflow.StageExecute))
		e.handoff("# Executed", "done")
		e.nextAuto()
		e.fake.SetIdle(true)

		prompt := "Weigh the options for the leftover quota risks across the scheduler retry paths"
		expectInput(t, e.engine.OnInput(e.ctx, engine.InputEvent{Text: prompt, Source: "interactive"}), engine.InputResult{Action: engine.InputHandled, SendAfter: &ports.SendSpec{Text: "/workflow", Opts: ports.SendOpts{ExpandTemplates: true}}})
		e.expectNotify("info", "router: opening a fresh Design session for this prompt.")
		if d.calls != 1 {
			t.Fatalf("decider calls = %d, want 1", d.calls)
		}
		must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
		runs := e.runIDs()
		if len(runs) != 2 {
			t.Fatalf("runs = %v, want a follow-up run", runs)
		}
		next := runs[0]
		if next == id {
			next = runs[1]
		}
		if got := e.readFile(e.store.ArtifactPath(next, workflow.StageResearch)); got != engine.RoutedFollowupContext+"\n" {
			t.Fatalf("research.md seed = %q, want the follow-up context", got)
		}
		if got := e.readFile(filepath.Join(e.store.RunDir(next), "prior.md")); got != handoffMarkdown(t, workflow.StageExecute, "# Executed")+"\n" {
			t.Fatalf("prior.md = %q", got)
		}
		e.beginStage()
		e.expectStatus("Endmin " + next + ": Design")
		if marker := e.marker(); marker.ID != next || marker.Stage != workflow.StageDesign {
			t.Fatalf("marker = %+v, want Design", marker)
		}
		e.expectNoSetModel()
	})
	t.Run("no git head", func(t *testing.T) {
		e := newEnv(t)
		d := e.routed(nil, verdictReply(`{"f":0.1,"s":"r","sp":0.9}`))
		e.engine.OnSessionStart(e.ctx)
		e.fake.SetCwd(t.TempDir())
		res := e.engine.OnInput(e.ctx, engine.InputEvent{Text: "Map how the quota prober tracks utilization across providers", Source: "interactive"})
		if res.Action != engine.InputHandled || res.SendAfter == nil || res.SendAfter.Text != "/workflow" {
			t.Fatalf("a workspace without Git must still start: %+v", res)
		}
		if d.calls != 1 || len(e.runIDs()) != 0 {
			t.Fatalf("calls %d runs %v", d.calls, e.runIDs())
		}
		e.expectNotify("info", "router: opening a fresh Research session for this prompt.")
	})
}

func TestRouter_QuestionsNeverStartARun(t *testing.T) {
	prompt := "how would you refactor the backup scheduler?"
	t.Run("complete verdict", func(t *testing.T) {
		e := newEnv(t)
		d := e.routed(nil, verdictReply(`{"f":0.1,"s":"r","sp":0.9}`))
		e.engine.OnSessionStart(e.ctx)
		e.passthrough(engine.InputEvent{Text: prompt, Source: "interactive"})
		if d.calls != 1 || len(e.fake.Notifies) != 0 || len(e.runIDs()) != 0 {
			t.Fatalf("a question must not start: calls %d notifies %+v runs %v", d.calls, e.fake.Notifies, e.runIDs())
		}
		e.expectNoSetModel()
	})
	t.Run("classify verdict", func(t *testing.T) {
		e := newEnv(t)
		e.fake.CompleteFn = func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error) {
			t.Fatal("a classify-mode decider must not be asked to chat")
			return ports.CompleteResponse{}, nil
		}
		calls := 0
		e.fake.ClassifyFn = func(_ context.Context, req ports.ClassifyRequest) (ports.ClassifyResult, error) {
			calls++
			return ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{
				"followup": {Type: "bool", Probability: 0.05},
				"stage":    {Type: "choice", Choice: "research", Probabilities: map[string]float64{"research": 0.45, "design": 0.25, "plan": 0.25, "none": 0.05}, Confidence: 0.45},
			}}, nil
		}
		cfg := modelconfig.Config{}
		cfg.Router = &modelconfig.Router{Enabled: true, Decider: "cloudflare-workers-ai/@cf/cloudflare/clef-flash", DeciderMode: "classify", Primary: &modelconfig.PrimaryRouter{Enabled: true}}
		e.engine = engine.New(e.fake, e.runner, availability.DefaultDoer(), engine.Config{AgentDir: e.agentDir, Endpoints: e.endpoints, Models: e.withLLM(cfg)})
		e.engine.OnSessionStart(e.ctx)
		e.passthrough(engine.InputEvent{Text: prompt, Source: "interactive"})
		if calls != 1 || len(e.fake.Notifies) != 0 || len(e.runIDs()) != 0 {
			t.Fatalf("a question must not start: calls %d notifies %+v runs %v", calls, e.fake.Notifies, e.runIDs())
		}
		e.expectNoSetModel()
	})
}

func TestRouter_SteersNeverStartARun(t *testing.T) {
	prompt := "please follow the proper workflow when resolving these issues"
	t.Run("complete verdict", func(t *testing.T) {
		e := newEnv(t)
		d := e.routed(nil, verdictReply(`{"f":0.1,"s":"r","sp":0.9}`))
		e.engine.OnSessionStart(e.ctx)
		e.passthrough(engine.InputEvent{Text: prompt, Source: "interactive"})
		if d.calls != 1 || len(e.fake.Notifies) != 0 || len(e.runIDs()) != 0 {
			t.Fatalf("a steer must not start: calls %d notifies %+v runs %v", d.calls, e.fake.Notifies, e.runIDs())
		}
		e.expectNoSetModel()
	})
	t.Run("classify verdict", func(t *testing.T) {
		e := newEnv(t)
		e.fake.CompleteFn = func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error) {
			t.Fatal("a classify-mode decider must not be asked to chat")
			return ports.CompleteResponse{}, nil
		}
		calls := 0
		e.fake.ClassifyFn = func(_ context.Context, req ports.ClassifyRequest) (ports.ClassifyResult, error) {
			calls++
			return ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{
				"followup": {Type: "bool", Probability: 0.05},
				"stage":    {Type: "choice", Choice: "research", Probabilities: map[string]float64{"research": 0.45, "design": 0.25, "plan": 0.25, "none": 0.05}, Confidence: 0.45},
			}}, nil
		}
		cfg := modelconfig.Config{}
		cfg.Router = &modelconfig.Router{Enabled: true, Decider: "cloudflare-workers-ai/@cf/cloudflare/clef-flash", DeciderMode: "classify", Primary: &modelconfig.PrimaryRouter{Enabled: true}}
		e.engine = engine.New(e.fake, e.runner, availability.DefaultDoer(), engine.Config{AgentDir: e.agentDir, Endpoints: e.endpoints, Models: e.withLLM(cfg)})
		e.engine.OnSessionStart(e.ctx)
		e.passthrough(engine.InputEvent{Text: prompt, Source: "interactive"})
		if calls != 1 || len(e.fake.Notifies) != 0 || len(e.runIDs()) != 0 {
			t.Fatalf("a steer must not start: calls %d notifies %+v runs %v", calls, e.fake.Notifies, e.runIDs())
		}
		e.expectNoSetModel()
	})
}

func TestRouter_NeverStartIntents(t *testing.T) {
	cases := []struct{ name, text string }{
		{"git", "push it"},
		{"git chain", "commit and push the changes"},
		{"control", "pause the workflow"},
		{"control redo", "redo the plan"},
		{"config", "use kimi this time"},
		{"config provider", "switch provider to z.ai"},
	}
	for i, tc := range cases {
		model := fmt.Sprintf("zai/glm-5.3-flash-intent-%d", i)
		t.Run(tc.name+" fresh", func(t *testing.T) {
			e := newEnv(t)
			d := e.routedWith(model, nil, verdictReply(`{"f":0.1,"s":"e","sp":0.9}`))
			e.engine.OnSessionStart(e.ctx)
			e.passthrough(engine.InputEvent{Text: tc.text, Source: "interactive"})
			if d.calls != 1 || len(e.fake.Notifies) != 0 || len(e.runIDs()) != 0 {
				t.Fatalf("%q must not start: calls %d notifies %+v runs %v", tc.text, d.calls, e.fake.Notifies, e.runIDs())
			}
			e.expectNoSetModel()
		})
		t.Run(tc.name+" after done", func(t *testing.T) {
			e := newEnv(t)
			d := e.routedWith(model+"-done", nil, verdictReply(`{"f":0.1,"s":"n","sp":0.9}`))
			id := e.startResearch(startPrompt)
			e.advanceTo(workflow.StageExecute)
			e.receipt(id, "implement", e.store.ArtifactPath(id, 3))
			e.handoff("# Executed", "done")
			e.nextAuto()
			e.fake.SetIdle(true)
			e.passthrough(engine.InputEvent{Text: tc.text, Source: "interactive"})
			if d.calls != 1 || len(e.runIDs()) != 1 {
				t.Fatalf("%q after a done run must not start: calls %d runs %v", tc.text, d.calls, e.runIDs())
			}
			e.expectNoSetModel()
		})
	}
}

func TestRouter_WorkflowControlOnlyJumpsOnStageMoves(t *testing.T) {
	e := newEnv(t)
	replies := map[string]string{
		"pause the workflow":            `{"f":0.05,"s":"e","sp":0.95}`,
		"skip to execute":               `{"f":0.05,"s":"e","sp":0.95}`,
		"go back to the previous stage": `{"f":0.05,"s":"d","sp":0.95}`,
	}
	d := e.routedWith("zai/glm-5.3-flash-jump", nil, func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		for key, body := range replies {
			if strings.Contains(req.Messages[0].Content, key) {
				return verdictReply(body)(nil, req)
			}
		}
		return ports.CompleteResponse{}, fmt.Errorf("unexpected prompt %q", req.Messages[0].Content)
	})
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StagePlan)

	e.passthrough(engine.InputEvent{Text: "pause the workflow", Source: "interactive"})
	if st := e.readState(id); st.Jump != nil || st.Stage != workflow.StagePlan || len(e.fake.Notifies) != 0 {
		t.Fatalf("pause must not jump: state %+v notifies %+v", st, e.fake.Notifies)
	}

	want := engine.InputResult{Action: engine.InputHandled, SendAfter: &ports.SendSpec{Text: "/workflow-next --auto", Opts: ports.SendOpts{ExpandTemplates: true}}}
	expectInput(t, e.engine.OnInput(e.ctx, engine.InputEvent{Text: "skip to execute", Source: "interactive"}), want)
	if st := e.readState(id); st.Jump == nil || *st.Jump != workflow.StageExecute || st.Stage != workflow.StagePlan {
		t.Fatalf("skip to execute must jump: state %+v", st)
	}
	must(t, e.engine.RunCommand(e.ctx, "workflow-next", "--auto"))

	expectInput(t, e.engine.OnInput(e.ctx, engine.InputEvent{Text: "go back to the previous stage", Source: "interactive"}), want)
	if st := e.readState(id); st.Jump == nil || *st.Jump != workflow.StageDesign || st.Stage != workflow.StageExecute {
		t.Fatalf("go back must jump: state %+v", st)
	}
	if d.calls != 3 {
		t.Fatalf("decider calls = %d, want 3", d.calls)
	}
	e.expectNoSetModel()
}

func TestRouter_VetoSuppressesTheRegexAutoStart(t *testing.T) {
	e := newEnv(t)
	d := e.routed(nil, verdictReply(`{"f":0.1,"s":"n","sp":0.9}`))
	e.engine.OnSessionStart(e.ctx)
	e.passthrough(engine.InputEvent{Text: startPrompt, Source: "interactive"})
	if d.calls != 1 || len(e.fake.Notifies) != 0 {
		t.Fatalf("calls = %d, notifies = %+v", d.calls, e.fake.Notifies)
	}
	must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
	e.expectNotify("warning", "Usage: /workflow <task> (up to 16 KiB)")
	if runs := e.runIDs(); len(runs) != 0 {
		t.Fatalf("a vetoed prompt must not queue a workflow: %v", runs)
	}
	e.expectNoSetModel()
}

func TestRouter_PassthroughWhenTheDeciderFails(t *testing.T) {
	jump := "Apply approach C: change the retry delay to 30 seconds and update the scheduler tests"
	cases := map[string]func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error){
		"bad json": verdictReply(`{"f":0.1,"s":"e"`),
		"stop reason error": func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return ports.CompleteResponse{StopReason: "error", ErrorMessage: "429", Content: []ports.ContentBlock{{Type: "text", Text: `{"f":0.1,"s":"e","sp":0.9}`}}}, nil
		},
		"transport error": func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return ports.CompleteResponse{}, fmt.Errorf("adapter is gone")
		},
		"timeout": func(ctx context.Context, _ ports.CompleteRequest) (ports.CompleteResponse, error) {
			<-ctx.Done()
			return ports.CompleteResponse{}, ctx.Err()
		},
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			d := e.routed(&modelconfig.PrimaryRouter{Enabled: true, TimeoutMs: 200}, reply)
			id := e.startResearch(startPrompt)
			e.advanceTo(workflow.StagePlan)
			before := len(e.fake.Notifies)
			started := time.Now()
			e.passthrough(engine.InputEvent{Text: jump, Source: "interactive"})
			if name == "timeout" && time.Since(started) < 200*time.Millisecond {
				t.Fatalf("the decider must be cut off at the timeout, got %v", time.Since(started))
			}
			if d.calls != 1 {
				t.Fatalf("decider calls = %d, want 1", d.calls)
			}
			if st := e.readState(id); st.Jump != nil || st.Stage != workflow.StagePlan || st.Outcome != "" {
				t.Fatalf("a failed verdict must change nothing: %+v", st)
			}
			if notifies := e.fake.Notifies[before:]; len(notifies) != 0 {
				t.Fatalf("a failed verdict must not notify: %+v", notifies)
			}
			e.passthrough(engine.InputEvent{Text: "Apply approach D: change the retry delay to 30 seconds and update the scheduler tests", Source: "interactive"})
			if st := e.readState(id); st.Jump != nil {
				t.Fatalf("the retry must also leave the stage alone: %+v", st)
			}
			e.expectNoSetModel()
		})
	}
}

func TestRouter_SkipsTheDeciderWhenItCannotAct(t *testing.T) {
	e := newEnv(t)
	replies := map[string]string{
		"sp 0.8":     `{"f":0.1,"s":"e","sp":0.8}`,
		"f 0.6":      `{"f":0.6,"s":"e","sp":0.95}`,
		"question":   `{"f":0.1,"s":"n","sp":0.95}`,
		"same stage": `{"f":0.1,"s":"p","sp":0.95}`,
	}
	d := e.routed(nil, func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		for key, body := range replies {
			if strings.Contains(req.Messages[0].Content, key) {
				return verdictReply(body)(nil, req)
			}
		}
		return verdictReply(`{"f":0.95,"s":"n","sp":0.5}`)(nil, req)
	})
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StagePlan)
	long := strings.Repeat("word ", workflow.HandoffBytes/5+1)
	for _, ev := range []engine.InputEvent{
		{Text: "Apply approach B: change the retry delay", Source: "extension"},
		{Text: "/workflow-pause", Source: "interactive"},
		{Text: "Apply approach B: change the retry delay", Source: "interactive", HasImages: true},
		{Text: long, Source: "interactive"},
	} {
		e.passthrough(ev)
	}
	e.fake.SetIdle(false)
	e.passthrough(engine.InputEvent{Text: "Apply approach B: change the retry delay", Source: "interactive"})
	e.fake.SetIdle(true)
	if d.calls != 0 {
		t.Fatalf("ineligible input must never reach the decider: %d calls", d.calls)
	}
	short := []string{"yes", "continue", "fix it", "why?"}
	for _, prompt := range short {
		e.passthrough(engine.InputEvent{Text: prompt, Source: "interactive"})
	}
	if d.calls != len(short) {
		t.Fatalf("short prompts must reach the decider: %d calls, want %d", d.calls, len(short))
	}
	for i, prompt := range short {
		if got := d.requests[i].Messages[0].Content; got != prompt {
			t.Fatalf("decider request %d = %q, want %q", i, got, prompt)
		}
	}
	if st := e.readState(id); st.Jump != nil || st.Stage != workflow.StagePlan {
		t.Fatalf("a follow-up verdict must leave the stage alone: %+v", st)
	}
	for _, prompt := range []string{"The sp 0.8 verdict is below the stage threshold", "The f 0.6 verdict reads as a follow-up", "A question about the plan: what is sp?", "Stay on the same stage for sp"} {
		e.passthrough(engine.InputEvent{Text: prompt, Source: "interactive"})
	}
	if d.calls != 8 {
		t.Fatalf("decider calls = %d, want 8", d.calls)
	}
	if st := e.readState(id); st.Jump != nil || st.Stage != workflow.StagePlan {
		t.Fatalf("state = %+v, want Plan without a jump", st)
	}
	e.execute("workflow_control", `{"action":"stop"}`)
	e.passthrough(engine.InputEvent{Text: "Apply approach E: change the retry delay and update the scheduler tests", Source: "interactive"})
	if d.calls != 8 {
		t.Fatalf("a closed stage marker must pass through without the decider: %d calls", d.calls)
	}
	e.expectNoSetModel()
}

func TestRouter_RoutesAfterCompletedRun(t *testing.T) {
	e := newEnv(t)
	d := e.routed(nil, verdictReply(`{"f":0.1,"s":"r","sp":0.95}`))
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	e.receipt(id, "implement", e.store.ArtifactPath(id, 3))
	e.handoff("# Executed", "done")
	e.nextAuto()
	if st := e.readState(id); !st.Completed || st.Cancelled || st.Escalated {
		t.Fatalf("state after finish = %+v", st)
	}
	e.fake.SetIdle(true)

	prompt := "Resolve the remaining scheduler risks across the retry and quota paths"
	expectInput(t, e.engine.OnInput(e.ctx, engine.InputEvent{Text: prompt, Source: "interactive"}), engine.InputResult{Action: engine.InputHandled, SendAfter: &ports.SendSpec{Text: "/workflow", Opts: ports.SendOpts{ExpandTemplates: true}}})
	if d.calls != 1 || d.requests[0].Messages[0].Content != prompt {
		t.Fatalf("decider calls = %d, requests = %+v", d.calls, d.requests)
	}
	e.expectNotify("info", "router: opening a fresh Research session for this prompt.")
	must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
	runs := e.runIDs()
	if len(runs) != 2 {
		t.Fatalf("runs = %v, want a follow-up run", runs)
	}
	next := runs[0]
	if next == id {
		next = runs[1]
	}
	root := e.store.RunDir(next)
	if got := e.readFile(filepath.Join(root, "task.md")); got != prompt+"\n"+fmt.Sprintf(workflow.FollowUpNoteFmt, id) {
		t.Fatalf("task.md = %q", got)
	}
	if got := e.readFile(filepath.Join(root, "prior.md")); got != handoffMarkdown(t, workflow.StageExecute, "# Executed")+"\n" {
		t.Fatalf("prior.md = %q", got)
	}
}

func TestRouter_ShortFollowUpsAfterFinishedRuns(t *testing.T) {
	finished := func(t *testing.T) (*env, *decider, string) {
		t.Helper()
		e := newEnv(t)
		d := e.routed(nil, verdictReply(`{"f":0.95,"s":"r","sp":0.9}`))
		id := e.startResearch(startPrompt)
		e.advanceTo(workflow.StageExecute)
		e.receipt(id, "implement", e.store.ArtifactPath(id, 3))
		e.handoff("# Executed", "done")
		e.nextAuto()
		if st := e.readState(id); !st.Completed || st.Cancelled || st.Escalated {
			t.Fatalf("state after finish = %+v", st)
		}
		e.fake.SetIdle(true)
		return e, d, id
	}

	t.Run("short follow-up starts a run", func(t *testing.T) {
		e, d, id := finished(t)
		prompt := "resolve all risks"
		expectInput(t, e.engine.OnInput(e.ctx, engine.InputEvent{Text: prompt, Source: "interactive"}), engine.InputResult{Action: engine.InputHandled, SendAfter: &ports.SendSpec{Text: "/workflow", Opts: ports.SendOpts{ExpandTemplates: true}}})
		if d.calls != 1 || d.requests[0].Messages[0].Content != prompt {
			t.Fatalf("decider calls = %d, requests = %+v", d.calls, d.requests)
		}
		must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
		runs := e.runIDs()
		if len(runs) != 2 {
			t.Fatalf("runs = %v, want a follow-up run", runs)
		}
		next := runs[0]
		if next == id {
			next = runs[1]
		}
		root := e.store.RunDir(next)
		if got := e.readFile(filepath.Join(root, "task.md")); got != prompt+"\n"+fmt.Sprintf(workflow.FollowUpNoteFmt, id) {
			t.Fatalf("task.md = %q", got)
		}
		if got := e.readFile(filepath.Join(root, "prior.md")); got != handoffMarkdown(t, workflow.StageExecute, "# Executed")+"\n" {
			t.Fatalf("prior.md = %q", got)
		}
	})

	t.Run("veto cannot suppress a short follow-up", func(t *testing.T) {
		e := newEnv(t)
		d := e.routed(nil, verdictReply(`{"f":0.1,"s":"n","sp":0.9}`))
		id := e.startResearch(startPrompt)
		e.advanceTo(workflow.StageExecute)
		e.receipt(id, "implement", e.store.ArtifactPath(id, 3))
		e.handoff("# Executed", "done")
		e.nextAuto()
		e.fake.SetIdle(true)

		prompt := "yes go ahead and resolve the remaining issues"
		expectInput(t, e.engine.OnInput(e.ctx, engine.InputEvent{Text: prompt, Source: "interactive"}), engine.InputResult{Action: engine.InputHandled, SendAfter: &ports.SendSpec{Text: "/workflow", Opts: ports.SendOpts{ExpandTemplates: true}}})
		if d.calls != 1 {
			t.Fatalf("decider calls = %d, want 1", d.calls)
		}
		must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
		if runs := e.runIDs(); len(runs) != 2 {
			t.Fatalf("runs = %v, want a follow-up run", runs)
		}
	})

	t.Run("approval passes through", func(t *testing.T) {
		e, d, _ := finished(t)
		prompt := "go ahead and push"
		e.passthrough(engine.InputEvent{Text: prompt, Source: "interactive"})
		if d.calls != 1 || d.requests[0].Messages[0].Content != prompt {
			t.Fatalf("decider calls = %d, requests = %+v", d.calls, d.requests)
		}
		if runs := e.runIDs(); len(runs) != 1 {
			t.Fatalf("runs = %v, want no new run", runs)
		}
	})

	t.Run("stopped run passes through", func(t *testing.T) {
		e := newEnv(t)
		d := e.routed(nil, verdictReply(`{"f":0.95,"s":"r","sp":0.9}`))
		id := e.startResearch(startPrompt)
		_, err := e.execute("workflow_control", `{"action":"stop"}`)
		must(t, err)
		if st := e.readState(id); !st.Completed || !st.Cancelled {
			t.Fatalf("state after stop = %+v", st)
		}
		e.fake.SetIdle(true)
		e.passthrough(engine.InputEvent{Text: "resolve all risks", Source: "interactive"})
		if d.calls != 0 {
			t.Fatalf("a stopped run must skip the decider: %d calls", d.calls)
		}
		if runs := e.runIDs(); len(runs) != 1 {
			t.Fatalf("runs = %v, want only %s", runs, id)
		}
	})

	t.Run("escalated run passes through", func(t *testing.T) {
		e := newEnv(t)
		d := e.routed(nil, verdictReply(`{"f":0.95,"s":"r","sp":0.9}`))
		id := e.startResearch(startPrompt)
		_, err := e.store.UpdateState(id, func(st *workflow.State) { st.Escalated = true })
		must(t, err)
		e.fake.SetSessionID("session-escalated-elsewhere")
		e.fake.SetIdle(true)
		e.passthrough(engine.InputEvent{Text: "resolve all risks", Source: "interactive"})
		if d.calls != 0 {
			t.Fatalf("an escalated run must skip the decider: %d calls", d.calls)
		}
		if runs := e.runIDs(); len(runs) != 1 {
			t.Fatalf("runs = %v, want only %s", runs, id)
		}
	})
}

func TestRouter_EveryInteractivePromptReachesTheDecider(t *testing.T) {
	e := newEnv(t)
	d := e.routed(nil, verdictReply(`{"f":0.95,"s":"n","sp":0.5}`))
	e.engine.OnSessionStart(e.ctx)
	prompts := []string{"ok", "sure", "go on", "what is this?", "Explain how the scheduler tracks the retry budget across the shared providers"}
	for i, prompt := range prompts {
		e.passthrough(engine.InputEvent{Text: prompt, Source: "interactive"})
		if d.calls != i+1 {
			t.Fatalf("after %q decider calls = %d, want %d", prompt, d.calls, i+1)
		}
		if got := d.requests[i].Messages[0].Content; got != prompt {
			t.Fatalf("decider request %d = %q, want %q", i, got, prompt)
		}
	}
	if len(e.fake.Notifies) != 0 || len(e.runIDs()) != 0 {
		t.Fatalf("follow-up verdicts must not act: notifies %+v runs %v", e.fake.Notifies, e.runIDs())
	}
	e.expectNoSetModel()
}

func TestRouter_ClassifyDeciderJumpsWithoutSetModel(t *testing.T) {
	e := newEnv(t)
	e.fake.CompleteFn = func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error) {
		t.Fatal("a classify-mode decider must not be asked to chat")
		return ports.CompleteResponse{}, nil
	}
	calls := 0
	var last ports.ClassifyRequest
	e.fake.ClassifyFn = func(_ context.Context, req ports.ClassifyRequest) (ports.ClassifyResult, error) {
		calls++
		last = req
		prompt := req.State["prompt"].(string)
		stage := "research"
		if strings.Contains(prompt, "approach E") {
			stage = "execute"
		}
		followup := 0.05
		if prompt == "yes" {
			followup = 0.95
		}
		return ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{
			"followup": {Type: "bool", Probability: followup},
			"stage":    {Type: "choice", Choice: stage, Probabilities: map[string]float64{stage: 0.95}, Confidence: 0.9},
		}}, nil
	}
	cfg := modelconfig.Config{}
	cfg.Router = &modelconfig.Router{Enabled: true, Decider: "cloudflare-workers-ai/@cf/cloudflare/clef-flash", DeciderMode: "classify", Primary: &modelconfig.PrimaryRouter{Enabled: true}}
	e.engine = engine.New(e.fake, e.runner, availability.DefaultDoer(), engine.Config{AgentDir: e.agentDir, Endpoints: e.endpoints, Models: e.withLLM(cfg)})
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StagePlan)
	if calls != 0 {
		t.Fatalf("starting stages must not consult the decider: %d calls", calls)
	}

	prompt := "Apply approach E: change the retry delay to 50 seconds and update the scheduler tests"
	expectInput(t, e.engine.OnInput(e.ctx, engine.InputEvent{Text: prompt, Source: "interactive"}), engine.InputResult{Action: engine.InputHandled, SendAfter: &ports.SendSpec{Text: "/workflow-next --auto", Opts: ports.SendOpts{ExpandTemplates: true}}})
	e.expectNotify("info", "router: switching to Execute for this prompt.")
	if calls != 1 || last.Model != (ports.ModelRef{Provider: "cloudflare-workers-ai", ID: "@cf/cloudflare/clef-flash"}) || len(last.Questions) != 2 || last.Questions["followup"].Type != "bool" || last.Questions["stage"].Type != "choice" {
		t.Fatalf("classify requests = %d, last = %+v", calls, last)
	}
	if state, ok := last.State["prompt"].(string); !ok || state != prompt || len(last.State) != 1 {
		t.Fatalf("state = %+v, want the prompt alone", last.State)
	}
	if st := e.readState(id); st.Jump == nil || *st.Jump != workflow.StageExecute {
		t.Fatalf("state = %+v, want a pending jump to Execute", st)
	}
	e.passthrough(engine.InputEvent{Text: "yes", Source: "interactive"})
	if calls != 2 {
		t.Fatalf("a short reply must still reach the decider: %d calls", calls)
	}
	if st := e.readState(id); st.Jump == nil || *st.Jump != workflow.StageExecute {
		t.Fatalf("a follow-up verdict must keep the pending jump: %+v", st)
	}
	e.fake.ClassifyFn = func(context.Context, ports.ClassifyRequest) (ports.ClassifyResult, error) {
		return ports.ClassifyResult{StopReason: "error", ErrorMessage: "429"}, nil
	}
	before := len(e.fake.Notifies)
	e.passthrough(engine.InputEvent{Text: "Apply approach F: change the retry delay to 35 seconds and update the scheduler tests", Source: "interactive"})
	if st := e.readState(id); st.Jump == nil || *st.Jump != workflow.StageExecute || len(e.fake.Notifies) != before {
		t.Fatalf("a failed classify must change nothing: %+v %+v", st, e.fake.Notifies[before:])
	}
	must(t, e.engine.RunCommand(e.ctx, "workflow-next", "--auto"))
	e.beginStage()
	if marker := e.marker(); marker.Stage != workflow.StageExecute || marker.Primary == nil || marker.Primary.ID != "glm-5.4" {
		t.Fatalf("marker = %+v, want Execute for the operator's model", marker)
	}
	e.expectNoSetModel()
}
