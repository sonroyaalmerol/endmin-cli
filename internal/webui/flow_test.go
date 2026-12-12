package webui

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
)

func flowRecord(t *testing.T) *record {
	t.Helper()
	return newRecord(nil, nil, "r1", core.Task{Text: "task"}, time.Now())
}

func flowKind(delta flowDelta, kind string) []flowNode {
	nodes := make([]flowNode, 0, len(delta.Nodes))
	for _, node := range delta.Nodes {
		if node.Kind == kind {
			nodes = append(nodes, node)
		}
	}
	return nodes
}

func flowEdgeKind(delta flowDelta, kind string) []flowEdge {
	edges := make([]flowEdge, 0, len(delta.Edges))
	for _, edge := range delta.Edges {
		if edge.Kind == kind {
			edges = append(edges, edge)
		}
	}
	return edges
}

func flowChunkEvent(eventType, text string) core.Event {
	return core.Event{Type: eventType, Data: agent.TextChunk{Content: acp.ContentBlock{Type: "text", Text: text}}}
}

func flowStageEvent(stage int, name string) core.Event {
	return core.Event{Type: eventStageUpdate, Data: map[string]any{"stage": stage, "name": name}}
}

func flowVerdictEvent(stage, verdict string) core.Event {
	return core.Event{Type: eventVerdict, Data: map[string]any{"stage": stage, "verdict": verdict, "reason": "reason"}}
}

func flowToolEvent(id, title, status string) core.Event {
	return core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{ToolCallID: id, Title: title, Kind: acp.ToolKindRead, Status: status}}
}

func TestFlowStageHandoffs(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(flowStageEvent(0, "research"))
	rec.apply(flowVerdictEvent("research", "pass"))
	rec.apply(flowStageEvent(1, "design"))
	rec.apply(flowVerdictEvent("design", "fail"))
	rec.apply(flowStageEvent(0, "research"))
	delta := rec.flowSnapshot(0)
	stages := flowKind(delta, "stage")
	if len(stages) != 3 {
		t.Fatalf("stage nodes = %d, want 3", len(stages))
	}
	if stages[0].Label != "research" || stages[1].Label != "design" || stages[2].Label != "research #2" {
		t.Fatalf("unexpected stage labels %q %q %q", stages[0].Label, stages[1].Label, stages[2].Label)
	}
	handoffs := flowEdgeKind(delta, "handoff")
	if len(handoffs) != 2 {
		t.Fatalf("handoff edges = %d, want 2", len(handoffs))
	}
	if handoffs[0].Label != "pass" {
		t.Fatalf("first handoff label = %q, want pass", handoffs[0].Label)
	}
	if handoffs[1].Label != "fail" {
		t.Fatalf("second handoff label = %q, want fail", handoffs[1].Label)
	}
}

func TestFlowChunksCoalesce(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(flowChunkEvent(eventThoughtChunk, "thin"))
	rec.apply(flowChunkEvent(eventThoughtChunk, "king"))
	rec.apply(flowChunkEvent(eventThoughtChunk, " done"))
	rec.apply(flowChunkEvent(eventMessageChunk, "hello"))
	delta := rec.flowSnapshot(0)
	thoughts := flowKind(delta, "thought")
	messages := flowKind(delta, "message")
	if len(thoughts) != 1 {
		t.Fatalf("thought nodes = %d, want 1", len(thoughts))
	}
	if len(messages) != 1 {
		t.Fatalf("message nodes = %d, want 1", len(messages))
	}
	if thoughts[0].Summary != "thinking done" {
		t.Fatalf("thought summary = %q, want %q", thoughts[0].Summary, "thinking done")
	}
	if thoughts[0].Label != "thinking done" {
		t.Fatalf("thought label = %q, want %q", thoughts[0].Label, "thinking done")
	}
	if thoughts[0].Label == "thin" {
		t.Fatal("thought label frozen at first chunk")
	}
	if messages[0].Summary != "hello" {
		t.Fatalf("message summary = %q, want hello", messages[0].Summary)
	}
}

func TestFlowToolLifecycle(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(flowToolEvent("call-1", "read file", acp.ToolStatusPending))
	first := flowKind(rec.flowSnapshot(0), "tool")
	if len(first) != 1 || first[0].Status != "running" {
		t.Fatalf("unexpected first tool %+v", first)
	}
	rec.apply(core.Event{Type: eventToolCallUpdate, Data: acp.ToolCallUpdate{ToolCallID: "call-1", Status: acp.ToolStatusCompleted}})
	updated := flowKind(rec.flowSnapshot(first[0].Seq), "tool")
	if len(updated) != 1 {
		t.Fatalf("updated tool nodes = %d, want 1", len(updated))
	}
	if updated[0].ID != first[0].ID {
		t.Fatalf("tool id = %q, want %q", updated[0].ID, first[0].ID)
	}
	if updated[0].Status != "ok" {
		t.Fatalf("tool status = %q, want ok", updated[0].Status)
	}
	if updated[0].Seq <= first[0].Seq {
		t.Fatalf("tool seq = %d, want > %d", updated[0].Seq, first[0].Seq)
	}
	rec.apply(flowToolEvent("call-2", "write file", acp.ToolStatusFailed))
	all := flowKind(rec.flowSnapshot(0), "tool")
	if len(all) != 2 {
		t.Fatalf("tool nodes = %d, want 2", len(all))
	}
	failed := all[1]
	if failed.Status != "failed" {
		t.Fatalf("tool status = %q, want failed", failed.Status)
	}
}

func TestFlowPermissionDecision(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(flowToolEvent("call-1", "run tests", acp.ToolStatusInProgress))
	rec.apply(core.Event{Type: eventPermissionRequest, Data: agent.PermissionPrompt{
		RequestID: "perm-1",
		ToolCall:  acp.ToolCallUpdate{ToolCallID: "call-1", Title: "run tests", Kind: acp.ToolKindExecute},
		Options:   []acp.PermissionOption{{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce}},
	}})
	delta := rec.flowSnapshot(0)
	perms := flowKind(delta, "permission")
	if len(perms) != 1 {
		t.Fatalf("permission nodes = %d, want 1", len(perms))
	}
	if perms[0].Status != "waiting" {
		t.Fatalf("permission status = %q, want waiting", perms[0].Status)
	}
	decides := flowEdgeKind(delta, "decides")
	if len(decides) != 1 {
		t.Fatalf("decides edges = %d, want 1", len(decides))
	}
	rec.apply(core.Event{Type: eventPermissionResolved, Data: agent.PermissionResolved{RequestID: "perm-1", OptionID: "allow-once", Kind: acp.PermissionAllowOnce}})
	delta = rec.flowSnapshot(0)
	perms = flowKind(delta, "permission")
	if perms[0].Status != "ok" {
		t.Fatalf("permission status = %q, want ok", perms[0].Status)
	}
	if got := flowDetailValue(perms[0].Detail, "Result"); got != "allow-once" {
		t.Fatalf("permission result = %q, want allow-once", got)
	}
}

func TestFlowSnapshotDelta(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(flowStageEvent(0, "research"))
	first := rec.flowSnapshot(0)
	for _, node := range first.Nodes {
		if node.Seq > first.Seq {
			t.Fatalf("node %q seq = %d, want <= %d", node.ID, node.Seq, first.Seq)
		}
	}
	rec.apply(flowToolEvent("call-1", "read", acp.ToolStatusPending))
	rec.apply(core.Event{Type: eventToolCallUpdate, Data: acp.ToolCallUpdate{ToolCallID: "call-1", Status: acp.ToolStatusCompleted}})
	next := rec.flowSnapshot(first.Seq)
	if len(next.Nodes) != 1 {
		t.Fatalf("delta nodes = %d, want 1", len(next.Nodes))
	}
	if next.Nodes[0].Kind != "tool" || next.Nodes[0].Status != "ok" {
		t.Fatalf("unexpected delta node %+v", next.Nodes[0])
	}
	rec.apply(flowToolEvent("call-2", "write", acp.ToolStatusCompleted))
	later := rec.flowSnapshot(next.Seq)
	if len(later.Nodes) != 1 {
		t.Fatalf("later delta nodes = %d, want 1", len(later.Nodes))
	}
	if later.Nodes[0].ID == next.Nodes[0].ID {
		t.Fatalf("later delta reused node id %q", later.Nodes[0].ID)
	}
}

func TestFlowTruncatesAtCap(t *testing.T) {
	previous := maxFlowNodes
	maxFlowNodes = 20
	defer func() { maxFlowNodes = previous }()
	rec := flowRecord(t)
	for i := 0; i < 40; i++ {
		rec.apply(flowToolEvent("call-"+strconv.Itoa(i), "tool", acp.ToolStatusCompleted))
	}
	delta := rec.flowSnapshot(0)
	if delta.Truncated == 0 {
		t.Fatal("delta truncated = 0, want > 0")
	}
	if len(delta.Nodes) > maxFlowNodes {
		t.Fatalf("node count = %d, want <= %d", len(delta.Nodes), maxFlowNodes)
	}
}

func TestFlowClipsLargeFields(t *testing.T) {
	rec := flowRecord(t)
	output := strings.Repeat("x", 40<<10)
	rec.apply(core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{ToolCallID: "call-1", Title: "big", Status: acp.ToolStatusCompleted, RawOutput: json.RawMessage(`{"output":"` + output + `"}`)}})
	tools := flowKind(rec.flowSnapshot(0), "tool")
	if len(tools) != 1 {
		t.Fatalf("tool nodes = %d, want 1", len(tools))
	}
	value := flowDetailValue(tools[0].Detail, "Output")
	if len(value) <= maxFlowField {
		t.Fatalf("output length = %d, want > %d", len(value), maxFlowField)
	}
	if len(value) > maxFlowField+len("\n… (truncated)") {
		t.Fatalf("output length = %d, want <= %d", len(value), maxFlowField+len("\n… (truncated)"))
	}
	if !strings.Contains(value, "truncated") {
		t.Fatalf("output missing truncation marker: %q", value[:64])
	}
}

func TestFlowFinishClosesNodes(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(core.Event{Type: eventTurnStart, Data: agent.TurnStart{Mode: "code", Model: "m-one"}})
	rec.apply(flowToolEvent("call-1", "read", acp.ToolStatusPending))
	rec.finish()
	if !rec.isEnded() {
		t.Fatal("record not ended")
	}
	delta := rec.flowSnapshot(0)
	if !delta.Ended {
		t.Fatal("delta ended = false, want true")
	}
	if delta.Failed {
		t.Fatal("delta failed = true, want false")
	}
	tools := flowKind(delta, "tool")
	if len(tools) != 1 || tools[0].Status != "ok" {
		t.Fatalf("unexpected tool nodes %+v", tools)
	}
	turns := flowKind(delta, "turn")
	if len(turns) != 1 || turns[0].Status != "ok" || turns[0].End == nil {
		t.Fatalf("unexpected turn nodes %+v", turns)
	}
	run := flowKind(delta, "run")
	if len(run) != 1 || run[0].Status != "ok" || run[0].End == nil {
		t.Fatalf("unexpected run node %+v", run)
	}
}

func TestFlowFinishResendsClosedNodes(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(flowStageEvent(0, "research"))
	rec.apply(flowToolEvent("call-1", "read", acp.ToolStatusPending))
	seq := rec.flowSnapshot(0).Seq
	rec.finish()
	delta := rec.flowSnapshot(seq)
	if !delta.Ended {
		t.Fatal("delta ended = false, want true")
	}
	if delta.Seq <= seq {
		t.Fatalf("delta seq = %d, want > %d", delta.Seq, seq)
	}
	run := flowKind(delta, "run")
	if len(run) != 1 {
		t.Fatalf("run nodes = %d, want 1", len(run))
	}
	if run[0].Status != "ok" {
		t.Fatalf("run status = %q, want ok", run[0].Status)
	}
	if run[0].Seq <= seq {
		t.Fatalf("run seq = %d, want > %d", run[0].Seq, seq)
	}
	tools := flowKind(delta, "tool")
	if len(tools) != 1 || tools[0].Status != "ok" {
		t.Fatalf("unexpected tool nodes %+v", tools)
	}
}
