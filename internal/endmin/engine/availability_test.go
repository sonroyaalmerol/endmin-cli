package engine_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func TestGuardrails_PrimaryReplacementAndRestore(t *testing.T) {
	e := newEnv(t)
	base := ports.ModelRef{Provider: "zai", ID: "glm-5.4"}
	dedicated := ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"}
	temporary := ports.ModelRef{Provider: "ollama-cloud", ID: "mimo-v2.6-flash"}
	e.fake.AvailableFn = listModels(base, dedicated, temporary)
	var switches []string
	e.fake.SetModelFn = func(model ports.ModelRef) bool {
		switches = append(switches, model.Key())
		return true
	}
	e.fake.SelectFn = func(_ context.Context, title string, options []string) (string, bool) {
		e.mu.Lock()
		e.selects = append(e.selects, selectCall{Title: title, Options: slices.Clone(options)})
		e.mu.Unlock()
		for _, option := range options {
			if strings.HasPrefix(option, "zai/") {
				t.Errorf("picker offered the depleted pool: %q in %v", option, options)
			}
		}
		for _, option := range options {
			if strings.HasPrefix(option, "ollama-cloud/") {
				return option, true
			}
		}
		return "", false
	}
	e.set(func() { e.ollamaRemaining = 40 })

	e.engine.OnAgentEnd(e.ctx, engine.AgentEndEvent{LastAssistant: engine.AssistantMessage{StopReason: "error", ErrorMessage: "429 quota reached"}})
	if len(e.selects) != 0 || len(switches) != 0 {
		t.Fatalf("agent_end must only record the failure: %v %v", e.selects, switches)
	}
	e.engine.OnAgentSettled(e.ctx, engine.SettledEvent{})
	if !slices.Equal(switches, []string{"ollama-cloud/mimo-v2.6-flash"}) {
		t.Fatalf("switches = %q, want one switch to the replacement", switches)
	}
	e.expectNotify("info", "Using ollama-cloud/mimo-v2.6-flash for future turns. The failed prompt was not resent.")
	if len(e.fake.Messages) != 0 {
		t.Fatalf("the failed prompt must not be resent: %+v", e.messages())
	}
	saved := loadReplacement(t, e.agentDir)
	if saved == nil || saved.Original != "zai/glm-5.4" || saved.Selected != "ollama-cloud/mimo-v2.6-flash" || saved.Blocked != "zai/glm-5.4" || saved.BlockedPool != "zai" || saved.CheckAfter == 0 {
		t.Fatalf("replacement = %+v", saved)
	}
	selects := e.selectCalls()
	if len(selects) != 1 || selects[0].Title != "primary: zai/glm-5.4 unavailable (429). Choose a temporary replacement." {
		t.Fatalf("picker = %+v", selects)
	}
	if got := endmintest.LabelsFrom(selects[0].Options); !slices.Equal(got, []string{"ollama-cloud/mimo-v2.6-flash", "Wait"}) || selects[0].Options[0] != "ollama-cloud/mimo-v2.6-flash — 40% included headroom" || selects[0].Options[1] != availability.WaitOption {
		t.Fatalf("picker options = %q", selects[0].Options)
	}

	if res := e.engine.OnInput(e.ctx, engine.InputEvent{Text: "new user task", Source: "interactive"}); res.Action != "" {
		t.Fatalf("OnInput = %+v, want pass-through", res)
	}
	if len(switches) != 1 {
		t.Fatalf("the replacement must be reused without a new switch: %q", switches)
	}

	held := *saved
	held.CheckAfter = 0
	must(t, availability.SaveReplacement(e.agentDir, role.Primary, held))
	if res := e.engine.OnInput(e.ctx, engine.InputEvent{Text: "another user task", Source: "interactive"}); res.Action != "" {
		t.Fatalf("OnInput = %+v, want pass-through", res)
	}
	if !slices.Equal(switches, []string{"ollama-cloud/mimo-v2.6-flash", "zai/glm-5.4"}) {
		t.Fatalf("switches = %q, want the original model restored once the cooldown passed", switches)
	}
	e.expectNotify("info", "primary: restored zai/glm-5.4")
	if loadReplacement(t, e.agentDir) != nil {
		t.Fatalf("the override must be cleared after a restore")
	}
}

func TestGuardrails_PrimaryNoModelAndFailures(t *testing.T) {
	e := newEnv(t)
	e.fake.SetCurrentModel(nil)
	e.fake.AvailableFn = listModels(ports.ModelRef{Provider: "ollama-cloud", ID: "mimo-v2.6-flash"})
	var switches []string
	e.fake.SetModelFn = func(model ports.ModelRef) bool {
		switches = append(switches, model.Key())
		return true
	}
	e.set(func() { e.ollamaRemaining = 40 })
	res := e.engine.OnInput(e.ctx, engine.InputEvent{Text: "new user task", Source: "interactive"})
	if res.Action != engine.InputHandled {
		t.Fatalf("without a primary model the prompt is held: %+v", res)
	}
	if !slices.Equal(switches, []string{"ollama-cloud/mimo-v2.6-flash"}) {
		t.Fatalf("switches = %q", switches)
	}
	selects := e.selectCalls()
	if len(selects) != 1 || selects[0].Title != "primary: primary/unconfigured unavailable (no active model). Choose a temporary replacement." {
		t.Fatalf("picker = %+v", selects)
	}
	if len(e.fake.Messages) != 0 {
		t.Fatalf("the prompt must not be sent while unconfigured: %+v", e.messages())
	}

	e.fake.SetCurrentModel(nil)
	e.fake.SetModelFn = func(ports.ModelRef) bool { return false }
	e.resetSelects()
	e.engine.OnInput(e.ctx, engine.InputEvent{Text: "new user task", Source: "interactive"})
	e.expectNotify("warning", "Could not activate ollama-cloud/mimo-v2.6-flash; no request was sent.")

	for _, ev := range []engine.InputEvent{
		{Text: "/model", Source: "interactive"},
	} {
		if res := e.engine.OnInput(e.ctx, ev); res.Action != "" {
			t.Fatalf("OnInput(%+v) = %+v, want pass-through", ev, res)
		}
	}
	e.fake.SetIdle(false)
	if res := e.engine.OnInput(e.ctx, engine.InputEvent{Text: "new user task", Source: "interactive"}); res.Action != "" {
		t.Fatalf("a busy session must not touch the model: %+v", res)
	}
	e.fake.SetIdle(true)

	e.fake.SetHasUI(false)
	e.fake.SetCurrentModel(&ports.Current{Provider: "zai", ID: "glm-5.4"})
	e.resetSelects()
	e.engine.OnAgentEnd(e.ctx, engine.AgentEndEvent{LastAssistant: engine.AssistantMessage{StopReason: "error", ErrorMessage: "429 quota reached"}})
	e.engine.OnAgentSettled(e.ctx, engine.SettledEvent{})
	if len(e.selectCalls()) != 0 || len(e.fake.SetModels) != 1 {
		t.Fatalf("without a UI nothing is offered or switched: %+v %+v", e.selectCalls(), e.fake.SetModels)
	}
}

func TestGuardrails_AgentEndIgnoresNonAvailabilityErrors(t *testing.T) {
	e := newEnv(t)
	e.engine.OnAgentEnd(e.ctx, engine.AgentEndEvent{LastAssistant: engine.AssistantMessage{StopReason: "stop", ErrorMessage: "429 quota reached"}})
	e.engine.OnAgentEnd(e.ctx, engine.AgentEndEvent{LastAssistant: engine.AssistantMessage{StopReason: "error", ErrorMessage: "syntax error"}})
	e.engine.OnAgentSettled(e.ctx, engine.SettledEvent{})
	e.engine.OnAgentEnd(e.ctx, engine.AgentEndEvent{LastAssistant: engine.AssistantMessage{StopReason: "error", ErrorMessage: "429 quota reached"}})
	e.engine.OnAgentSettled(e.ctx, engine.SettledEvent{Aborted: true})
	if len(e.selectCalls()) != 0 {
		t.Fatalf("non-availability errors and aborted runs must not open the picker: %+v", e.selectCalls())
	}
	e.engine.OnAgentEnd(e.ctx, engine.AgentEndEvent{LastAssistant: engine.AssistantMessage{StopReason: "error", ErrorMessage: "429 quota reached"}})
	e.fake.SetCurrentModel(&ports.Current{Provider: "ollama-cloud", ID: "mimo"})
	e.engine.OnAgentSettled(e.ctx, engine.SettledEvent{})
	if len(e.selectCalls()) != 0 {
		t.Fatalf("a failure recorded for another model must not open the picker: %+v", e.selectCalls())
	}
	e.engine.OnSessionStart(e.ctx)
	e.fake.SetCurrentModel(&ports.Current{Provider: "zai", ID: "glm-5.4"})
	e.engine.OnAgentSettled(e.ctx, engine.SettledEvent{})
	if len(e.selectCalls()) != 0 {
		t.Fatalf("a fresh session runtime must drop stale failures: %+v", e.selectCalls())
	}
}

func TestGuardrails_ModelReplacementClearCommand(t *testing.T) {
	e := newEnv(t)
	must(t, e.engine.RunCommand(e.ctx, "model-replacement-clear", "nope"))
	e.expectNotify("warning", "Usage: /model-replacement-clear primary|scout|reviewer|compactor|classifier")
	must(t, availability.SaveReplacement(e.agentDir, role.Reviewer, availability.Replacement{Original: "antigravity/x", CheckAfter: 1}))
	must(t, e.engine.RunCommand(e.ctx, "model-replacement-clear", " reviewer "))
	if loadReplacement(t, e.agentDir) != nil {
		t.Fatalf("the review override must be cleared")
	}
	e.expectNotify("info", "Cleared the reviewer override. Use /model to change an already active primary model.")
	must(t, e.engine.RunCommand(e.ctx, "model-replacement-clear", "primary"))
	e.expectNotify("info", "Cleared the primary override. Use /model to change an already active primary model.")
}

func (e *env) resetSelects() {
	e.mu.Lock()
	e.selects = nil
	e.mu.Unlock()
}

func loadReplacement(t *testing.T, agentDir string) *availability.Replacement {
	t.Helper()
	saved, err := availability.LoadReplacement(agentDir, role.Primary)
	must(t, err)
	return saved
}

func TestGuardrails_InputHandlerOrder(t *testing.T) {
	e := newEnv(t)
	e.fake.SetCurrentModel(nil)
	e.fake.SelectFn = func(_ context.Context, _ string, options []string) (string, bool) {
		return options[len(options)-1], true
	}
	e.engine.OnSessionStart(e.ctx)
	res := e.engine.OnInput(e.ctx, engine.InputEvent{Text: startPrompt, Source: "interactive"})
	if res.Action != engine.InputHandled || res.SendAfter != nil {
		t.Fatalf("OnInput = %+v, want the availability handler to stop the chain", res)
	}
	if len(e.fake.Notifies) != 0 {
		t.Fatalf("workflow-sessions must not queue a workflow after a handled input: %+v", e.fake.Notifies)
	}
	base := len(e.messages())
	e.settle()
	if len(e.messages()) != base || len(e.runIDs()) != 0 {
		t.Fatalf("nothing may be dispatched: %+v", e.messages()[base:])
	}

	e.fake.SetCurrentModel(&ports.Current{Provider: "zai", ID: "glm-5.4"})
	e.resetSelects()
	res = e.engine.OnInput(e.ctx, engine.InputEvent{Text: startPrompt, Source: "interactive"})
	if res.Action != engine.InputHandled || res.SendAfter == nil || *res.SendAfter != (ports.SendSpec{Text: "/workflow", Opts: ports.SendOpts{ExpandTemplates: true}}) {
		t.Fatalf("with a model the same prompt must auto-start: %+v", res)
	}
	if len(e.selectCalls()) != 0 {
		t.Fatalf("no picker expected with a healthy primary: %+v", e.selectCalls())
	}
}

func TestGuardrails_SettledRunsBothHandlers(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.fake.AvailableFn = listModels(
		ports.ModelRef{Provider: "zai", ID: "glm-5.4"},
		ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"},
		ports.ModelRef{Provider: "ollama-cloud", ID: "mimo-v2.6-flash"},
	)
	e.set(func() { e.ollamaRemaining = 40 })
	e.engine.OnAgentEnd(e.ctx, engine.AgentEndEvent{LastAssistant: engine.AssistantMessage{StopReason: "error", ErrorMessage: "429 quota reached"}})
	base := len(e.messages())
	e.settle()
	if len(e.selectCalls()) != 1 || e.selectCalls()[0].Title != "primary: zai/glm-5.4 unavailable (429). Choose a temporary replacement." {
		t.Fatalf("the availability handler must run first: %+v", e.selectCalls())
	}
	if cur := e.fake.Current(); cur == nil || cur.Key() != "ollama-cloud/mimo-v2.6-flash" {
		t.Fatalf("model = %+v, want the picked replacement", cur)
	}
	if got := e.messages()[base:]; len(got) != 1 || got[0].Text != e.repairMessage() {
		t.Fatalf("the sessions handler must still nudge: %+v", got)
	}
	if marker := e.marker(); marker.ID != id {
		t.Fatalf("marker = %+v", marker)
	}
}
