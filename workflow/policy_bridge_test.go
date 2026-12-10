package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	endminworkflow "github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func TestBridgeCallWorkspaceClassification(t *testing.T) {
	cases := []struct {
		name   string
		call   acp.ToolCallUpdate
		want   string
		bridge bool
		native bool
	}{
		{"prefixed read_file", acp.ToolCallUpdate{Name: "mcp_workflow_read_file"}, llm.ReadFileToolName, true, false},
		{"double prefixed edit_file", acp.ToolCallUpdate{Name: "mcp__workflow__edit_file"}, llm.EditFileToolName, true, false},
		{"prefixed grep_search", acp.ToolCallUpdate{Name: "workflow_grep_search"}, llm.GrepSearchToolName, true, false},
		{"legacy prefixed grep", acp.ToolCallUpdate{Name: "mcp_workflow_grep"}, llm.GrepToolName, true, false},
		{"bare edit_file bridge args", acp.ToolCallUpdate{Name: llm.EditFileToolName, RawInput: []byte(`{"path":"a.go","old":"a","new":"b"}`)}, llm.EditFileToolName, true, true},
		{"bare read_file bridge args", acp.ToolCallUpdate{Name: llm.ReadFileToolName, RawInput: []byte(`{"path":"a.go","offset":1,"limit":5}`)}, llm.ReadFileToolName, true, true},
		{"bare edit_file native args", acp.ToolCallUpdate{Name: llm.EditFileToolName, RawInput: []byte(`{"TargetFile":"a.go","CodeEdit":"x","Instruction":"y"}`)}, "", false, true},
		{"bare read_file native args", acp.ToolCallUpdate{Name: llm.ReadFileToolName, RawInput: []byte(`{"absolutePath":"a.go"}`)}, "", false, true},
		{"bare edit_file mixed args", acp.ToolCallUpdate{Name: llm.EditFileToolName, RawInput: []byte(`{"path":"a.go","CodeEdit":"x"}`)}, "", false, true},
		{"bare glob_files", acp.ToolCallUpdate{Name: llm.GlobFilesToolName, RawInput: []byte(`{"pattern":"*.go"}`)}, llm.GlobFilesToolName, true, false},
		{"bare grep_search", acp.ToolCallUpdate{Name: llm.GrepSearchToolName, RawInput: []byte(`{"pattern":"x"}`)}, llm.GrepSearchToolName, true, false},
		{"bare grep_search bridge args", acp.ToolCallUpdate{Name: llm.GrepSearchToolName, RawInput: []byte(`{"pattern":"x","path":"."}`)}, llm.GrepSearchToolName, true, false},
		{"bare grep_search native args", acp.ToolCallUpdate{Name: llm.GrepSearchToolName, RawInput: []byte(`{"Query":"x","SearchPath":"."}`)}, "", false, false},
		{"bare glob_files native args", acp.ToolCallUpdate{Name: llm.GlobFilesToolName, RawInput: []byte(`{"Pattern":"*.go","SearchDirectory":"."}`)}, "", false, false},
		{"bare edit_file missing new", acp.ToolCallUpdate{Name: llm.EditFileToolName, RawInput: []byte(`{"path":"a.go","old":"a"}`)}, "", false, true},
		{"bare bash", acp.ToolCallUpdate{Name: llm.BashToolName, RawInput: []byte(`{"command":"cat f"}`)}, "", false, false},
		{"bare write", acp.ToolCallUpdate{Name: llm.WriteToolName, RawInput: []byte(`{"path":"a.go","content":"x"}`)}, "", false, false},
		{"bare ls", acp.ToolCallUpdate{Name: llm.ListToolName, RawInput: []byte(`{"path":"."}`)}, "", false, false},
		{"bare legacy read", acp.ToolCallUpdate{Name: llm.ReadToolName, RawInput: []byte(`{"path":"a.go"}`)}, "", false, false},
		{"bare read_file invalid input", acp.ToolCallUpdate{Name: llm.ReadFileToolName, RawInput: []byte(`[1]`)}, "", false, true},
		{"bare glob_files non-object", acp.ToolCallUpdate{Name: llm.GlobFilesToolName, RawInput: []byte(`"x"`)}, "", false, false},
		{"bare edit_file null input", acp.ToolCallUpdate{Name: llm.EditFileToolName, RawInput: []byte(`null`)}, "", false, true},
		{"server key", acp.ToolCallUpdate{RawInput: []byte(`{"server":"workflow","tool":"edit_file"}`)}, llm.EditFileToolName, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, bridge := bridgeCall(tc.call)
			if bridge != tc.bridge || got != tc.want {
				t.Fatalf("bridgeCall = (%q, %v), want (%q, %v)", got, bridge, tc.want, tc.bridge)
			}
			_, native := nativeAgyTool(tc.call)
			if native != tc.native {
				t.Fatalf("nativeAgyTool = %v, want %v", native, tc.native)
			}
		})
	}
}

func TestBareWorkspaceCallTitles(t *testing.T) {
	call := acp.ToolCallUpdate{Title: llm.EditFileToolName, RawInput: []byte(`{"path":"a.go","old":"a","new":"b"}`)}
	if got, ok := bareWorkspaceCall(call); !ok || got != llm.EditFileToolName {
		t.Fatalf("bareWorkspaceCall = (%q, %v), want %q", got, ok, llm.EditFileToolName)
	}
	plain := acp.ToolCallUpdate{Name: llm.GlobFilesToolName, RawInput: []byte(`{"pattern":"*.go"}`)}
	if got, ok := bareWorkspaceCall(plain); !ok || got != llm.GlobFilesToolName {
		t.Fatalf("bareWorkspaceCall = (%q, %v), want %q", got, ok, llm.GlobFilesToolName)
	}
	for _, name := range []string{llm.BashToolName, llm.WriteToolName, llm.ListToolName, llm.ReadToolName, llm.GrepToolName, llm.FindToolName, llm.EditToolName} {
		call := acp.ToolCallUpdate{Name: name, RawInput: []byte(`{"path":"a.go","command":"ls","content":"x"}`)}
		if got, ok := bareWorkspaceCall(call); ok || got != "" {
			t.Fatalf("bareWorkspaceCall(%q) = (%q, %v), want no bridge call", name, got, ok)
		}
	}
	legacy := acp.ToolCallUpdate{Name: llm.ReadToolName}
	if got, ok := bareWorkspaceCall(legacy); ok || got != "" {
		t.Fatalf("bareWorkspaceCall(legacy read) = (%q, %v), want no bridge call", got, ok)
	}
	engine := acp.ToolCallUpdate{Name: "workflow_read"}
	if got, ok := bareWorkspaceCall(engine); ok || got != "" {
		t.Fatalf("bareWorkspaceCall(workflow_read) = (%q, %v), want no bridge call", got, ok)
	}
}

func TestStagePolicyBareWorkspaceCalls(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	host.setEntries(stageEntries(endmin.StageExecute))
	decide := func(call acp.ToolCallUpdate) agent.Decision {
		t.Helper()
		decision, err := host.policy().Decide(context.Background(), agent.PermissionRequest{
			SessionID: host.SessionID(),
			Request:   acp.PermissionRequest{SessionID: host.SessionID(), ToolCall: call},
		})
		if err != nil {
			t.Fatal(err)
		}
		return decision
	}
	bridgeShaped := acp.ToolCallUpdate{ToolCallID: "call-bridge", Name: llm.EditFileToolName, RawInput: []byte(`{"path":"main.go","old":"a","new":"b"}`)}
	if decision := decide(bridgeShaped); decision.Verdict != agent.VerdictAllow {
		t.Fatalf("bridge-shaped edit_file = %d (%s), want allow", decision.Verdict, decision.Reason)
	}
	glob := acp.ToolCallUpdate{ToolCallID: "call-glob", Name: llm.GlobFilesToolName, RawInput: []byte(`{"pattern":"*.go"}`)}
	if decision := decide(glob); decision.Verdict != agent.VerdictAllow {
		t.Fatalf("bare glob_files = %d (%s), want allow", decision.Verdict, decision.Reason)
	}
}

func TestStagePolicyBareWorkspaceNamesAreNotBridge(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	host.setEntries(stageEntries(endmin.StageExecute))
	cases := []struct {
		name  string
		input string
	}{
		{llm.BashToolName, `{"command":"cat f"}`},
		{llm.WriteToolName, `{"path":"main.go","content":"x"}`},
		{llm.ListToolName, `{"path":"."}`},
		{llm.ReadToolName, `{"path":"main.go"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			call := acp.ToolCallUpdate{ToolCallID: "call-" + tc.name, Name: tc.name, Kind: acp.ToolKindExecute, RawInput: []byte(tc.input)}
			if _, bridge := bridgeCall(call); bridge {
				t.Fatalf("bare %s was classified as a bridge call", tc.name)
			}
			decision, err := host.policy().Decide(context.Background(), agent.PermissionRequest{
				SessionID: host.SessionID(),
				Request:   acp.PermissionRequest{SessionID: host.SessionID(), ToolCall: call},
			})
			if err != nil {
				t.Fatal(err)
			}
			if decision.Verdict == agent.VerdictAllow && decision.Reason == tc.name {
				t.Fatalf("bare %s short-circuited to an allow", tc.name)
			}
		})
	}
}

func TestStagePolicyBareBridgeChecks(t *testing.T) {
	decide := func(t *testing.T, stage int, active []string, call acp.ToolCallUpdate) agent.Decision {
		t.Helper()
		f := newFixture(t, nil)
		f.host.setEntries(stageEntries(stage))
		if active != nil {
			f.host.SetActive(active)
		}
		decision, err := f.host.policy().Decide(context.Background(), agent.PermissionRequest{
			SessionID: f.host.SessionID(),
			Request:   acp.PermissionRequest{SessionID: f.host.SessionID(), ToolCall: call},
		})
		if err != nil {
			t.Fatal(err)
		}
		return decision
	}
	edit := acp.ToolCallUpdate{ToolCallID: "call-bare-edit", Name: llm.EditFileToolName, RawInput: []byte(`{"path":"main.go","old":"a","new":"b"}`)}
	decision := decide(t, endmin.StageResearch, nil, edit)
	if decision.Verdict != agent.VerdictReject || !strings.Contains(decision.Reason, ErrPolicyReject.Error()) || !strings.Contains(decision.Reason, acp.ToolKindEdit) {
		t.Fatalf("bare edit_file in research = %d (%s), want a stage rejection", decision.Verdict, decision.Reason)
	}
	edit.ToolCallID = "call-prefixed-edit"
	edit.Name = "mcp__workflow__edit_file"
	if decision := decide(t, endmin.StageResearch, nil, edit); decision.Verdict != agent.VerdictAllow {
		t.Fatalf("prefixed edit_file = %d (%s), want allow", decision.Verdict, decision.Reason)
	}
	outside := acp.ToolCallUpdate{ToolCallID: "call-outside-read", Name: llm.ReadFileToolName, RawInput: []byte(`{"path":"/etc/passwd","offset":1,"limit":5}`)}
	decision = decide(t, endmin.StageExecute, nil, outside)
	if decision.Verdict != agent.VerdictReject || !strings.Contains(decision.Reason, agent.ErrPathDenied.Error()) {
		t.Fatalf("bare read_file outside = %d (%s), want a path rejection", decision.Verdict, decision.Reason)
	}
	inside := acp.ToolCallUpdate{ToolCallID: "call-inside-read", Name: llm.ReadFileToolName, RawInput: []byte(`{"path":"main.go","offset":1,"limit":5}`)}
	if decision := decide(t, endmin.StageExecute, nil, inside); decision.Verdict != agent.VerdictAllow {
		t.Fatalf("bare read_file inside = %d (%s), want allow", decision.Verdict, decision.Reason)
	}
	inactive := acp.ToolCallUpdate{ToolCallID: "call-inactive-edit", Name: llm.EditFileToolName, RawInput: []byte(`{"path":"main.go","old":"a","new":"b"}`)}
	decision = decide(t, endmin.StageExecute, []string{llm.ReadToolName}, inactive)
	if decision.Verdict != agent.VerdictReject || !strings.Contains(decision.Reason, ErrInactiveTool.Error()) {
		t.Fatalf("bare edit_file with an inactive tool = %d (%s), want an inactive rejection", decision.Verdict, decision.Reason)
	}
}

func TestStagePolicyBareEditFileHonorsEngineBlock(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	marker := endmin.Marker{ID: "run-AbCdEf", Stage: endmin.StageExecute}
	raw, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	host.setEntries([]endmin.Entry{{Type: endmin.MarkerType, Data: raw}})
	store, err := endminworkflow.Open(host.opts.AgentDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.SaveState(marker.ID, endminworkflow.State{SessionID: host.SessionID(), Stage: endmin.StageExecute}); err != nil {
		t.Fatal(err)
	}
	block, _ := host.engine.OnToolCall(context.Background(), endmin.ToolCallEvent{ToolName: llm.EditToolName, Input: map[string]any{"path": "main.go"}})
	if block == nil || !block.Block || !strings.Contains(block.Reason, endminworkflow.ErrExecuteDirectWrite) {
		t.Fatalf("engine edit = %+v, want the direct-write block", block)
	}
	call := acp.ToolCallUpdate{ToolCallID: "call-bare-edit-engine", Name: llm.EditFileToolName, RawInput: []byte(`{"path":"main.go","old":"a","new":"b"}`)}
	decision, err := host.policy().Decide(context.Background(), agent.PermissionRequest{
		SessionID: host.SessionID(),
		Request:   acp.PermissionRequest{SessionID: host.SessionID(), ToolCall: call},
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Verdict != agent.VerdictReject || !strings.Contains(decision.Reason, endminworkflow.ErrExecuteDirectWrite) {
		t.Fatalf("bare edit_file = %d (%s), want the engine block", decision.Verdict, decision.Reason)
	}
}

func TestStagePolicyNativeShapedEditFileFallsBack(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.AgentProfile = &agyagent.Profile{Name: agyagent.AgentName}
	})
	f.host.fallbackWait = time.Millisecond
	call := acp.ToolCallUpdate{ToolCallID: "call-native", Name: llm.EditFileToolName, RawInput: []byte(`{"TargetFile":"a.go","CodeEdit":"x"}`)}
	decision, err := f.host.policy().Decide(context.Background(), agent.PermissionRequest{
		SessionID: f.host.SessionID(),
		Request:   acp.PermissionRequest{SessionID: f.host.SessionID(), ToolCall: call},
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Verdict != agent.VerdictReject || !strings.Contains(decision.Reason, agyagent.ErrAgentFallback.Error()) {
		t.Fatalf("decision = %d (%s), want the agent fallback rejection", decision.Verdict, decision.Reason)
	}
}

func TestObserveIgnoresBridgeShapedBareEditFile(t *testing.T) {
	var events eventLog
	f := newFixture(t, func(opts *Options) {
		opts.Events = events.sink
		opts.AgentProfile = &agyagent.Profile{Name: agyagent.AgentName}
	})
	f.host.observe(agent.Event{Type: agent.EventToolCall, SessionID: f.host.SessionID(), Data: acp.ToolCallUpdate{
		ToolCallID: "call-observe",
		Name:       llm.EditFileToolName,
		Status:     acp.ToolStatusInProgress,
		RawInput:   []byte(`{"path":"a.go","old":"a","new":"b"}`),
	}})
	if got := events.count(EventAgentFallback); got != 0 {
		t.Fatalf("agent fallbacks = %d, want none for a bridge-shaped call", got)
	}
}

func TestBridgeEditFileStageAndConfinement(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	call := func(tool string, args map[string]any) (string, bool) {
		t.Helper()
		result, err := callBridgeTool(t, host, tool, args)
		if err != nil {
			t.Fatal(err)
		}
		return result.Text, result.IsError
	}
	if err := os.WriteFile(filepath.Join(host.Cwd(), "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	host.setEntries(stageEntries(endmin.StageResearch))
	if text, isErr := call(llm.EditFileToolName, map[string]any{"path": "main.go", "old": "package main", "new": "package cmd"}); !isErr || !strings.Contains(text, ErrPolicyReject.Error()) || !strings.Contains(text, acp.ToolKindEdit) {
		t.Fatalf("edit_file in research = %q (error %v)", text, isErr)
	}
	host.setEntries(stageEntries(endmin.StageExecute))
	storePath := filepath.Join(host.opts.AgentDir, "workflow-store.db")
	if text, isErr := call(llm.EditFileToolName, map[string]any{"path": storePath, "old": "a", "new": "b"}); !isErr || !strings.Contains(text, ErrAgentDirPath.Error()) {
		t.Fatalf("edit_file inside the agent dir = %q (error %v)", text, isErr)
	}
	if text, isErr := call(llm.EditFileToolName, map[string]any{"path": filepath.Join("..", "outside.go"), "old": "a", "new": "b"}); !isErr || !strings.Contains(text, llm.ErrPathEscape.Error()) {
		t.Fatalf("edit_file escaping the workspace = %q (error %v)", text, isErr)
	}
	if text, isErr := call(llm.EditFileToolName, map[string]any{"path": "main.go", "old": "package main", "new": "package cmd"}); isErr || !strings.Contains(text, "replaced 1 occurrence(s)") {
		t.Fatalf("edit_file in execute = %q (error %v)", text, isErr)
	}
	data, err := os.ReadFile(filepath.Join(host.Cwd(), "main.go"))
	if err != nil || string(data) != "package cmd\n" {
		t.Fatalf("edited file = %q, %v", data, err)
	}
}

func TestWorkspaceToolNamesDoNotCollide(t *testing.T) {
	want := []string{
		llm.ReadFileToolName,
		llm.ListToolName,
		llm.GlobFilesToolName,
		llm.GrepSearchToolName,
		llm.EditFileToolName,
		llm.WriteToolName,
		llm.BashToolName,
	}
	if !slices.Equal(WorkspaceToolNames, want) {
		t.Fatalf("WorkspaceToolNames = %v, want %v", WorkspaceToolNames, want)
	}
	f := newFixture(t, nil)
	describe := f.host.describe()
	names := make([]string, 0, len(describe.Tools))
	for _, spec := range describe.Tools {
		names = append(names, spec.Name)
		if slices.Contains(WorkspaceToolNames, spec.Name) {
			t.Fatalf("engine tool %q collides with a workspace tool", spec.Name)
		}
		if slices.Contains(PassthroughToolNames, spec.Name) {
			t.Fatalf("engine tool %q collides with a passthrough tool", spec.Name)
		}
	}
	if !slices.Contains(names, "get_symbols") {
		t.Fatalf("engine tools %v lack get_symbols", names)
	}
	if err := f.host.checkToolCollision(); err != nil {
		t.Fatal(err)
	}
	for _, name := range WorkspaceToolNames {
		if slices.Contains(PassthroughToolNames, name) {
			t.Fatalf("workspace tool %q collides with a passthrough tool", name)
		}
	}
}
