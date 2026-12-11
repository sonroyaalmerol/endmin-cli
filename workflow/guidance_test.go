package workflow

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	endminworkflow "github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func decideBare(t *testing.T, host *Host, call acp.ToolCallUpdate) agent.Decision {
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

func TestInactiveToolGuidanceNamesOnlyActiveTools(t *testing.T) {
	f := newFixture(t, nil)
	f.host.setEntries(stageEntries(endmin.StageResearch))
	f.host.SetActive([]string{llm.ReadToolName, "workflow_handoff"})
	result, err := callBridgeTool(t, f.host, endmin.ToolWorkflowKnowledgeSearch, map[string]any{"query": "scheduler", "path": "knowledge/index.md"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("inactive knowledge search = %+v, want an error", result)
	}
	text := result.Text
	if !strings.Contains(text, ErrInactiveTool.Error()) {
		t.Fatalf("inactive text %q lacks the sentinel", text)
	}
	if !strings.Contains(text, ". In Research use: ") || !strings.Contains(text, ". Next: ") {
		t.Fatalf("inactive text %q lacks the stage guidance", text)
	}
	if !strings.Contains(text, "read, workflow_handoff") {
		t.Fatalf("inactive text %q does not list the active tools", text)
	}
	if strings.Contains(text, "discover_worker") {
		t.Fatalf("inactive text %q names an inactive tool", text)
	}
}

func TestPolicyGuidanceForInactiveWorkspaceTool(t *testing.T) {
	f := newFixture(t, nil)
	f.host.setEntries(stageEntries(endmin.StageExecute))
	f.host.SetActive([]string{llm.ReadToolName})
	decision := decideBare(t, f.host, acp.ToolCallUpdate{
		ToolCallID: "call-guide-edit",
		Name:       llm.EditFileToolName,
		RawInput:   []byte(`{"path":"main.go","old":"a","new":"b"}`),
	})
	if decision.Verdict != agent.VerdictReject {
		t.Fatalf("inactive edit_file = %d (%s), want reject", decision.Verdict, decision.Reason)
	}
	if !strings.Contains(decision.Reason, ErrInactiveTool.Error()) || !strings.Contains(decision.Reason, ". In Execute use: read. ") {
		t.Fatalf("inactive edit_file reason = %q", decision.Reason)
	}
	if !strings.Contains(decision.Reason, "Next: "+endminworkflow.NextExecuteWrites) {
		t.Fatalf("inactive edit_file reason = %q", decision.Reason)
	}
}

func TestResearchReadsOutsideTheWorkspace(t *testing.T) {
	outside := t.TempDir()
	notes := filepath.Join(outside, "notes.md")
	if err := os.WriteFile(notes, []byte("outside notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(outside, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, ".ssh", "id_rsa")
	if err := os.WriteFile(secret, []byte("key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, nil)
	f.host.setEntries(stageEntries(endmin.StageResearch))

	decision := decideBare(t, f.host, acp.ToolCallUpdate{
		ToolCallID: "call-outside-notes",
		Name:       llm.ReadFileToolName,
		RawInput:   []byte(`{"path":` + quote(notes) + `,"offset":1,"limit":5}`),
	})
	if decision.Verdict != agent.VerdictAllow {
		t.Fatalf("research read of an outside file = %d (%s), want allow", decision.Verdict, decision.Reason)
	}
	hidden := decideBare(t, f.host, acp.ToolCallUpdate{
		ToolCallID: "call-outside-secret",
		Name:       llm.ReadFileToolName,
		RawInput:   []byte(`{"path":` + quote(secret) + `,"offset":1,"limit":5}`),
	})
	if hidden.Verdict != agent.VerdictReject || !strings.Contains(hidden.Reason, agent.ErrPathDenied.Error()) {
		t.Fatalf("research read of a hidden path = %d (%s), want a path denial", hidden.Verdict, hidden.Reason)
	}

	result, err := callBridgeTool(t, f.host, llm.ReadFileToolName, map[string]any{"path": notes})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !strings.Contains(result.Text, "outside notes") {
		t.Fatalf("read_file(outside) = %+v", result)
	}
	denied, err := callBridgeTool(t, f.host, llm.ReadFileToolName, map[string]any{"path": secret})
	if err != nil {
		t.Fatal(err)
	}
	if !denied.IsError || !strings.Contains(denied.Text, llm.ErrPathEscape.Error()) {
		t.Fatalf("read_file(hidden) = %+v, want a path escape", denied)
	}

	f.host.setEntries(stageEntries(endmin.StageDesign))
	design := decideBare(t, f.host, acp.ToolCallUpdate{
		ToolCallID: "call-design-notes",
		Name:       llm.ReadFileToolName,
		RawInput:   []byte(`{"path":` + quote(notes) + `,"offset":1,"limit":5}`),
	})
	if design.Verdict != agent.VerdictReject {
		t.Fatalf("design read of an outside file = %d (%s), want reject", design.Verdict, design.Reason)
	}
}

func TestBridgeToolsDropKnowledgeSearchWithoutAMap(t *testing.T) {
	f := newFixture(t, nil)
	f.host.setEntries(stageEntries(endmin.StageResearch))
	names := func() []string {
		out := make([]string, 0, 32)
		for _, tool := range (&bridgeHandler{host: f.host}).Tools() {
			out = append(out, tool.Name)
		}
		return out
	}
	if slices.Contains(names(), endmin.ToolWorkflowKnowledgeSearch) {
		t.Fatalf("tools/list advertises knowledge search without a map: %v", names())
	}
	store, err := endminworkflow.Open(f.host.opts.AgentDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.WriteFile(filepath.Join(store.RunDir("run-AbCdEf"), "knowledge", "index.md"), []byte("map\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(names(), endmin.ToolWorkflowKnowledgeSearch) {
		t.Fatalf("tools/list hides knowledge search despite a map: %v", names())
	}
}

func quote(value string) string {
	return `"` + strings.ReplaceAll(value, `\`, `\\`) + `"`
}

func TestInactiveToolGuidanceNamesDiscoverWorkerWhenActive(t *testing.T) {
	f := newFixture(t, nil)
	f.host.setEntries(stageEntries(endmin.StageResearch))
	f.host.SetActive([]string{llm.ReadToolName, endminworkflow.ToolDiscoverWorker})
	result, err := callBridgeTool(t, f.host, endmin.ToolWorkflowKnowledgeSearch, map[string]any{"query": "scheduler", "path": "knowledge/index.md"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("inactive knowledge search = %+v, want an error", result)
	}
	if !strings.Contains(result.Text, ". In Research use: discover_worker, read. ") {
		t.Fatalf("inactive text %q does not list discover_worker", result.Text)
	}
	if !strings.Contains(result.Text, "Next: "+endminworkflow.NextDiscover) {
		t.Fatalf("inactive text %q lacks the discover next step", result.Text)
	}
}

func TestResearchOutsideRecursiveToolsRefused(t *testing.T) {
	outside := t.TempDir()
	notes := filepath.Join(outside, "notes.txt")
	if err := os.WriteFile(notes, []byte("needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, nil)
	f.host.setEntries(stageEntries(endmin.StageResearch))
	f.host.SetActive([]string{llm.ReadToolName, llm.ListToolName, llm.GlobFilesToolName, llm.GrepSearchToolName, endminworkflow.ToolDiscoverWorker})
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{llm.GrepSearchToolName, map[string]any{"pattern": "needle", "path": outside}},
		{llm.GlobFilesToolName, map[string]any{"pattern": "*", "path": outside}},
	} {
		result, err := callBridgeTool(t, f.host, tc.tool, tc.args)
		if err != nil {
			t.Fatalf("%s: %v", tc.tool, err)
		}
		if !result.IsError || !strings.Contains(result.Text, llm.ErrPathEscape.Error()) {
			t.Fatalf("%s outside = %+v, want a path escape", tc.tool, result)
		}
		if !strings.Contains(result.Text, "Next: ") {
			t.Fatalf("%s outside refusal %q lacks guidance", tc.tool, result.Text)
		}
	}
	read, err := callBridgeTool(t, f.host, llm.ReadFileToolName, map[string]any{"path": notes, "offset": 1, "limit": 5})
	if err != nil {
		t.Fatal(err)
	}
	if read.IsError || !strings.Contains(read.Text, "needle") {
		t.Fatalf("read_file(outside) = %+v", read)
	}
	list, err := callBridgeTool(t, f.host, llm.ListToolName, map[string]any{"path": outside})
	if err != nil {
		t.Fatal(err)
	}
	if list.IsError || !strings.Contains(list.Text, "notes.txt") {
		t.Fatalf("ls(outside) = %+v", list)
	}
}

func TestResearchOutsidePseudoFilesRefused(t *testing.T) {
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("the pseudo filesystem is unavailable")
	}
	f := newFixture(t, nil)
	f.host.setEntries(stageEntries(endmin.StageResearch))
	result, err := callBridgeTool(t, f.host, llm.ReadFileToolName, map[string]any{"path": "/proc/self/environ", "offset": 1, "limit": 5})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(result.Text, llm.ErrPathEscape.Error()) {
		t.Fatalf("read_file(/proc/self/environ) = %+v, want a path escape", result)
	}
	decision := decideBare(t, f.host, acp.ToolCallUpdate{
		ToolCallID: "call-pseudo",
		Name:       llm.ReadFileToolName,
		RawInput:   []byte(`{"path":"/proc/self/environ"}`),
	})
	if decision.Verdict == agent.VerdictAllow {
		t.Fatalf("policy allowed /proc/self/environ")
	}
}
