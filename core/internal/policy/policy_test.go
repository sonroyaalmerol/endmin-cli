package policy

import (
	"context"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

var testTools = Tools{
	Types:  []string{"workflow_handoff", "workflow_start", "workflow_control"},
	Bridge: []string{"workflow_handoff", "workflow_start", "workflow_control", toolloop.ReadFileToolName, toolloop.EditFileToolName, toolloop.GrepSearchToolName, toolloop.GlobFilesToolName},
}

func TestBridgeCallDetection(t *testing.T) {
	cases := []struct {
		name string
		call acp.ToolCallUpdate
		want string
		ok   bool
	}{
		{"bare name", acp.ToolCallUpdate{Name: "workflow_handoff"}, "workflow_handoff", true},
		{"mcp prefix", acp.ToolCallUpdate{Name: "mcp__workflow__workflow_handoff"}, "workflow_handoff", true},
		{"slash prefix", acp.ToolCallUpdate{Name: "workflow/workflow_handoff"}, "workflow_handoff", true},
		{"dot prefix", acp.ToolCallUpdate{Name: "workflow.workflow_handoff"}, "workflow_handoff", true},
		{"underscore prefix", acp.ToolCallUpdate{Name: "workflow_workflow_handoff"}, "workflow_handoff", true},
		{"title", acp.ToolCallUpdate{Title: "mcp__workflow__workflow_start"}, "workflow_start", true},
		{"raw server", acp.ToolCallUpdate{RawInput: []byte(`{"server":"workflow","tool":"workflow_control"}`)}, "workflow_control", true},
		{"raw server bare", acp.ToolCallUpdate{RawInput: []byte(`{"server":"workflow"}`)}, "", true},
		{"call mcp tool", acp.ToolCallUpdate{RawInput: []byte(`{"ServerName":"workflow","ToolName":"workflow_handoff","Arguments":{}}`)}, "workflow_handoff", true},
		{"native", acp.ToolCallUpdate{Name: "edit"}, "", false},
		{"unrelated", acp.ToolCallUpdate{Name: "custom_tool"}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := BridgeCall(tc.call, testTools)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("BridgeCall = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestBridgeCallWorkspaceClassification(t *testing.T) {
	cases := []struct {
		name   string
		call   acp.ToolCallUpdate
		want   string
		bridge bool
		native bool
	}{
		{"prefixed read_file", acp.ToolCallUpdate{Name: "mcp_workflow_read_file"}, toolloop.ReadFileToolName, true, false},
		{"double prefixed edit_file", acp.ToolCallUpdate{Name: "mcp__workflow__edit_file"}, toolloop.EditFileToolName, true, false},
		{"prefixed grep_search", acp.ToolCallUpdate{Name: "workflow_grep_search"}, toolloop.GrepSearchToolName, true, false},
		{"removed legacy prefixed grep", acp.ToolCallUpdate{Name: "mcp_workflow_grep"}, "", false, false},
		{"bare edit_file bridge args", acp.ToolCallUpdate{Name: toolloop.EditFileToolName, RawInput: []byte(`{"path":"a.go","old":"a","new":"b"}`)}, toolloop.EditFileToolName, true, true},
		{"bare read_file bridge args", acp.ToolCallUpdate{Name: toolloop.ReadFileToolName, RawInput: []byte(`{"path":"a.go","offset":1,"limit":5}`)}, toolloop.ReadFileToolName, true, true},
		{"bare edit_file native args", acp.ToolCallUpdate{Name: toolloop.EditFileToolName, RawInput: []byte(`{"TargetFile":"a.go","CodeEdit":"x","Instruction":"y"}`)}, "", false, true},
		{"bare read_file native args", acp.ToolCallUpdate{Name: toolloop.ReadFileToolName, RawInput: []byte(`{"absolutePath":"a.go"}`)}, "", false, true},
		{"bare edit_file mixed args", acp.ToolCallUpdate{Name: toolloop.EditFileToolName, RawInput: []byte(`{"path":"a.go","CodeEdit":"x"}`)}, "", false, true},
		{"bare glob_files", acp.ToolCallUpdate{Name: toolloop.GlobFilesToolName, RawInput: []byte(`{"pattern":"*.go"}`)}, toolloop.GlobFilesToolName, true, false},
		{"bare grep_search", acp.ToolCallUpdate{Name: toolloop.GrepSearchToolName, RawInput: []byte(`{"pattern":"x"}`)}, toolloop.GrepSearchToolName, true, false},
		{"bare grep_search bridge args", acp.ToolCallUpdate{Name: toolloop.GrepSearchToolName, RawInput: []byte(`{"pattern":"x","path":"."}`)}, toolloop.GrepSearchToolName, true, false},
		{"bare grep_search native args", acp.ToolCallUpdate{Name: toolloop.GrepSearchToolName, RawInput: []byte(`{"Query":"x","SearchPath":"."}`)}, "", false, false},
		{"bare glob_files native args", acp.ToolCallUpdate{Name: toolloop.GlobFilesToolName, RawInput: []byte(`{"Pattern":"*.go","SearchDirectory":"."}`)}, "", false, false},
		{"bare edit_file missing new", acp.ToolCallUpdate{Name: toolloop.EditFileToolName, RawInput: []byte(`{"path":"a.go","old":"a"}`)}, "", false, true},
		{"bare edit_file list of edits", acp.ToolCallUpdate{Name: toolloop.EditFileToolName, RawInput: []byte(`{"edits":[{"path":"a.go","old":"a","new":"b"}]}`)}, toolloop.EditFileToolName, true, true},
		{"bare run_program", acp.ToolCallUpdate{Name: toolloop.RunProgramToolName, RawInput: []byte(`{"argv":["cat","f"]}`)}, "", false, false},
		{"bare write", acp.ToolCallUpdate{Name: toolloop.WriteToolName, RawInput: []byte(`{"path":"a.go","content":"x"}`)}, "", false, false},
		{"bare ls", acp.ToolCallUpdate{Name: toolloop.ListToolName, RawInput: []byte(`{"path":"."}`)}, "", false, false},
		{"bare legacy read", acp.ToolCallUpdate{Name: toolloop.ReadToolName, RawInput: []byte(`{"path":"a.go"}`)}, "", false, false},
		{"bare read_file invalid input", acp.ToolCallUpdate{Name: toolloop.ReadFileToolName, RawInput: []byte(`[1]`)}, "", false, true},
		{"bare glob_files non-object", acp.ToolCallUpdate{Name: toolloop.GlobFilesToolName, RawInput: []byte(`"x"`)}, "", false, false},
		{"bare edit_file null input", acp.ToolCallUpdate{Name: toolloop.EditFileToolName, RawInput: []byte(`null`)}, "", false, true},
		{"server key", acp.ToolCallUpdate{RawInput: []byte(`{"server":"workflow","tool":"edit_file"}`)}, toolloop.EditFileToolName, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, bridge := BridgeCall(tc.call, testTools)
			if bridge != tc.bridge || got != tc.want {
				t.Fatalf("BridgeCall = (%q, %v), want (%q, %v)", got, bridge, tc.want, tc.bridge)
			}
			_, native := NativeAgyTool(tc.call)
			must.Equal(t, native, tc.native)
		})
	}
}

type fencedHost struct {
	awayHost
	denied string
}

func (h fencedHost) Tools() Tools                     { return testTools }
func (h fencedHost) ToolActive(string) bool           { return true }
func (h fencedHost) RecordPolicyBlock(string, string) {}
func (h fencedHost) PathAllowed(_ context.Context, path string, mode guard.Access) error {
	if path == h.denied && mode == guard.WriteAccess {
		return guard.ErrOutsideDenied
	}
	return nil
}

func TestEveryPathOfAListOfEditsIsChecked(t *testing.T) {
	call := acp.ToolCallUpdate{Name: toolloop.EditFileToolName, RawInput: []byte(`{"edits":[{"path":"a.go","old":"a","new":"b"},{"path":"/outside/b.go","old":"a","new":"b"}]}`)}
	for name, resolved := range map[string][]string{"no location": nil, "only the first path as a location": {"a.go"}} {
		t.Run(name, func(t *testing.T) {
			decision := New(fencedHost{denied: "/outside/b.go"}, nil).Check(t.Context(), call, resolved, nil)
			if decision.Verdict != agent.VerdictReject {
				t.Fatalf("decision = %+v, want a refusal because the second edit is outside", decision)
			}
			if allowed := New(fencedHost{}, nil).Check(t.Context(), call, resolved, nil); allowed.Verdict != agent.VerdictAllow {
				t.Fatalf("decision = %+v, want the edits allowed when both paths are", allowed)
			}
		})
	}
}

type awayHost struct {
	Host
	asked *[]string
}

func (awayHost) MarkPermission(string)                                   {}
func (awayHost) Away() bool                                              { return true }
func (awayHost) PastEnd() (string, bool)                                 { return "", false }
func (awayHost) Tools() Tools                                            { return Tools{} }
func (awayHost) ToolKnown(string) bool                                   { return false }
func (awayHost) PathAllowed(context.Context, string, guard.Access) error { return nil }
func (awayHost) OnToolCall(context.Context, adapter.ToolCallEvent) *adapter.Block {
	return nil
}

func (h awayHost) DecidePermission(_ context.Context, req agent.PermissionRequest) agent.Decision {
	*h.asked = append(*h.asked, req.Request.ToolCall.Name+" "+string(req.Request.ToolCall.RawInput))
	return agent.Decision{Verdict: agent.VerdictReject}
}

func TestAnAwayDecisionOnRunToolIsAboutTheRealTool(t *testing.T) {
	var asked []string
	call := acp.ToolCallUpdate{Name: mcp.RunToolName, RawInput: []byte(`{"name":"deploy_probe","arguments":{"host":"db"}}`)}
	if _, err := New(awayHost{asked: &asked}, nil).Decide(t.Context(), agent.PermissionRequest{Request: acp.PermissionRequest{ToolCall: call}}); err != nil {
		t.Fatal(err)
	}
	if want := []string{`deploy_probe {"host":"db"}`}; !slices.Equal(asked, want) {
		t.Fatalf("asked about %q, want %q", asked, want)
	}
}
