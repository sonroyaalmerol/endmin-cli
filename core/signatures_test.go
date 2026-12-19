package core

import (
	"encoding/json"
	"fmt"
	"net"
	"reflect"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func TestToolSignaturesNameRequiredArgumentsFirstAndTheirChoices(t *testing.T) {
	text := toolSignatures(BridgeServerURL, []mcp.Tool{{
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
	if got := f.host.agyNotesFor(&hostRuntime{key: "api"}, "zai/glm-5", -1).String(); got != "" {
		t.Fatalf("an API model got signatures: %q", got)
	}
	if got := f.host.agyNotesFor(nil, "antigravity/gemini-4-neon-high", -1).String(); !strings.Contains(got, "## Tool arguments") || strings.Contains(got, "## Overrides") {
		t.Fatalf("an antigravity model key got incorrect guidance: %q", got)
	}
	if got := f.host.agyNotesFor(&hostRuntime{key: "custom", profile: &agent.AgyProfile{}}, "gemini-4-neon-high", -1).String(); !strings.Contains(got, "## Tool arguments") {
		t.Fatalf("a bare agy model id on a profiled runtime got no signatures: %q", got)
	}
	if got := f.host.agyNotesFor(&hostRuntime{key: workflowDefaultRuntimeKey, resolved: spec.DriverProvider}, "gemini-4-neon-high", -1).String(); !strings.Contains(got, "## Tool arguments") {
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

// Session creation precedes the stage swap. List through the actual socket
// after opening another stage to catch lists accidentally tied to host state.
func TestBridgeDiscoveryFollowsIncomingStageAcrossProviders(t *testing.T) {
	f := newFixture(t, nil)
	h := f.host
	h.setEntries(stageEntries(workflow.StageExecute))
	h.SetActive(coding.StageTools(workflow.StageExecute))
	for _, stage := range []int{workflow.StageResearch, workflow.StageDesign, workflow.StagePlan, workflow.StageExecute} {
		t.Run(workflow.StageName(stage), func(t *testing.T) {
			opts := agent.SessionOptions{McpServers: []acp.McpServer{h.bridge.stageServer(stage)}, SystemPrompt: bridgeGuidance.Text()}
			agy := h.sessionAttempt(opts, nil, "antigravity/gemini-4-hydrogen-low", "gemini-4-hydrogen-low", stage)
			api := h.sessionAttempt(opts, &hostRuntime{key: "api"}, "zai/glm-5", "glm-5", stage)
			other := h.sessionAttempt(opts, &hostRuntime{key: "acp"}, "acp/example", "example", stage)
			if !reflect.DeepEqual(api.McpServers, other.McpServers) || api.McpServers[0].Name != BridgeServerURL || !reflect.DeepEqual(agy.McpServers[0].Env, api.McpServers[0].Env) {
				t.Fatal("attempts disagree on bridge scope or mutated the base options")
			}
			if api.SystemPrompt.String() != other.SystemPrompt.String() || !strings.HasPrefix(agy.SystemPrompt.String(), api.SystemPrompt.String()) || strings.Contains(api.SystemPrompt.String(), "## Tool arguments") {
				t.Fatal("provider guidance leaked or displaced the common prompt")
			}
			server := agy.McpServers[0]
			if server.Name != agyServerName(stage) || !strings.Contains(agy.SystemPrompt.String(), "ServerName: "+server.Name+".") {
				t.Fatal("AGY signature list points at the wrong server")
			}
			var dialer net.Dialer
			conn, err := dialer.DialContext(t.Context(), base.BridgeNetwork(h.bridge.Path), h.bridge.Path)
			if err != nil {
				t.Fatal(err)
			}
			client := mcp.NewConn(t.Context(), conn, conn, mcp.ServerInfo{Name: "test", Version: "1"})
			defer client.Close()
			if _, err = fmt.Fprintln(conn, server.Env[0].Value); err != nil {
				t.Fatal(err)
			}
			if err = client.Initialize(t.Context()); err != nil {
				t.Fatal(err)
			}
			tools, err := client.ListTools(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			offered := map[string]bool{}
			for _, tool := range tools {
				offered[tool.Name] = true
				if strings.Contains(agy.SystemPrompt.String(), "- "+tool.Name+"(") == tool.Meta.AlwaysLoad {
					t.Errorf("%s signature and eager metadata disagree", tool.Name)
				}
			}
			execute := stage == workflow.StageExecute
			for tool, want := range map[string]bool{"read_file": true, "grep_search": true, "edit_file": execute, "bash": execute, "go_check": execute, coding.ToolImplementWorkerName: execute, coding.ToolDiscoverWorkerName: stage == workflow.StageResearch || execute, coding.ToolWorkflowStart: false, coding.ToolWorkflowHandoff: true, WaitToolName: true, AskUserToolName: true} {
				if offered[tool] != want {
					t.Errorf("%s offered = %v, want %v", tool, offered[tool], want)
				}
			}
			for _, call := range []acp.ToolCallUpdate{{Name: "mcp_" + server.Name + "_read_file"}, {Name: "call_mcp_tool", RawInput: json.RawMessage(fmt.Sprintf(`{"ServerName":%q,"ToolName":"read_file"}`, server.Name))}} {
				if name, ok := bridgeCall(call); !ok || name != "read_file" {
					t.Errorf("bridge call %s resolved to %q", call.Name, name)
				}
			}
		})
	}
}
