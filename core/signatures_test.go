package core

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

func TestToolSignaturesNameRequiredArgumentsFirstAndTheirChoices(t *testing.T) {
	text := toolSignatures([]mcp.Tool{{
		Name:        "git_inspect",
		InputSchema: json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"type":"string","enum":["status","diff","log","show"]},"paths":{"type":"array"},"limit":{"type":"integer"},"ref":{"type":"string"}}}`),
	}, {Name: "workflow_ls", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "read_file", InputSchema: json.RawMessage(`{"type":"object"}`), Meta: mcp.ToolMeta{AlwaysLoad: true}}}).String()
	if strings.Contains(text, "read_file") {
		t.Fatalf("signatures list a tool agy loads as a function:\n%s", text)
	}
	for _, want := range []string{"- git_inspect(action: status|diff|log|show, limit?: integer, paths?: array, ref?)", "- workflow_ls()"} {
		if !strings.Contains(text, want) {
			t.Fatalf("signatures lack %q:\n%s", want, text)
		}
	}
}

func TestOnlyAgySessionsGetToolSignatures(t *testing.T) {
	f := newFixture(t, nil)
	if got := f.host.agyNotesFor(&hostRuntime{key: "api"}, "zai/glm-5").String(); got != "" {
		t.Fatalf("an API model got signatures: %q", got)
	}
	if got := f.host.agyNotesFor(nil, "antigravity/gemini-4-neon-high").String(); !strings.Contains(got, "## Tool arguments") || !strings.Contains(got, "## Overrides") {
		t.Fatalf("an antigravity model key got no signatures or overrides: %q", got)
	}
	if got := f.host.agyNotesFor(&hostRuntime{key: "custom", profile: &agent.AgyProfile{}}, "gemini-4-neon-high").String(); !strings.Contains(got, "## Tool arguments") {
		t.Fatalf("a bare agy model id on a profiled runtime got no signatures: %q", got)
	}
	if got := f.host.agyNotesFor(&hostRuntime{key: workflowDefaultRuntimeKey, resolved: spec.DriverProvider}, "gemini-4-neon-high").String(); !strings.Contains(got, "## Tool arguments") {
		t.Fatalf("a bare agy model id on a resolved agy runtime got no signatures: %q", got)
	}
}

func TestAMixedFailoverGivesToolSignaturesOnlyToTheAgyAttempt(t *testing.T) {
	mgr := newStaticRuntimeManager(t, poolDefaultKey, "api", "antigravity")
	mgr.hosts["api"].SetScript(testkit.Script{NewSessionErr: "api down", NewSessionFail: 1})
	host := newPoolHost(t, mgr)
	host.opts.Models = spec.ModelConfig{Roles: map[spec.Role][]string{
		spec.Primary: {"zai/glm-5", "antigravity/gemini-4-neon"},
	}}
	if _, err := host.NewSession(t.Context(), stageSpec(t, workflow.StageResearch)); err != nil {
		t.Fatal(err)
	}
	apiSessions := mgr.hosts["api"].Fake().NewSessions()
	if len(apiSessions) == 0 {
		t.Fatal("the api runtime started no session")
	}
	if got := apiSessions[len(apiSessions)-1].Meta.Antigravity.SystemPrompt.Append; strings.Contains(got, "## Tool arguments") {
		t.Fatalf("the api attempt got tool signatures:\n%s", got)
	}
	agySessions := mgr.hosts["antigravity"].Fake().NewSessions()
	if len(agySessions) == 0 {
		t.Fatal("the failover never reached the agy runtime")
	}
	got := agySessions[len(agySessions)-1].Meta.Antigravity.SystemPrompt.Append
	if strings.Count(got, "## Tool arguments") != 1 {
		t.Fatalf("the agy attempt got %d tool signature lists, want 1:\n%s", strings.Count(got, "## Tool arguments"), got)
	}
}

func TestAFailedAgyAttemptDoesNotLeakToolSignaturesToTheApiAttempt(t *testing.T) {
	mgr := newStaticRuntimeManager(t, poolDefaultKey, "api", "antigravity")
	mgr.hosts["antigravity"].SetScript(testkit.Script{NewSessionErr: "agy down", NewSessionFail: 1})
	host := newPoolHost(t, mgr)
	host.opts.Models = spec.ModelConfig{Roles: map[spec.Role][]string{
		spec.Primary: {"antigravity/gemini-4-neon", "zai/glm-5"},
	}}
	if _, err := host.NewSession(t.Context(), stageSpec(t, workflow.StageResearch)); err != nil {
		t.Fatal(err)
	}
	if got := len(mgr.hosts["antigravity"].Fake().NewSessions()); got == 0 {
		t.Fatal("the agy attempt was never made")
	}
	apiSessions := mgr.hosts["api"].Fake().NewSessions()
	if len(apiSessions) == 0 {
		t.Fatal("the failover never reached the api runtime")
	}
	if got := apiSessions[len(apiSessions)-1].Meta.Antigravity.SystemPrompt.Append; strings.Contains(got, "## Tool arguments") {
		t.Fatalf("the api attempt inherited tool signatures from the failed agy attempt:\n%s", got)
	}
}

func TestAStageSessionDoesNotHearTheConversationBeforeASwitch(t *testing.T) {
	f := newFixture(t, nil)
	carried := "what the ops workflow did"
	f.host.carried.Store(&carried)
	if got := f.host.carriedFor(true); got != "" {
		t.Fatalf("a stage session got %q", got)
	}
	if got := f.host.carriedFor(false); got != carried {
		t.Fatalf("the chat session got %q, want what was carried", got)
	}
}
