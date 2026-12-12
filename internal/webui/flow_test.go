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
	if len(handoffs) != 1 {
		t.Fatalf("handoff edges = %d, want 1", len(handoffs))
	}
	loops := flowEdgeKind(delta, "loop")
	if len(loops) != 1 {
		t.Fatalf("loop edges = %d, want 1", len(loops))
	}
	if handoffs[0].Label != "pass" {
		t.Fatalf("first handoff label = %q, want pass", handoffs[0].Label)
	}
	if loops[0].Label != "fail" {
		t.Fatalf("loop label = %q, want fail", loops[0].Label)
	}
	if got := flowDetailValue(stages[1].Detail, "From"); got != "research (verdict: pass)" {
		t.Fatalf("design From = %q, want research (verdict: pass)", got)
	}
	if got := flowDetailValue(stages[2].Detail, "From"); got != "design (verdict: fail)" {
		t.Fatalf("research #2 From = %q, want design (verdict: fail)", got)
	}
	if stages[1].Outcome != "fail" {
		t.Fatalf("design outcome = %q, want fail", stages[1].Outcome)
	}
}

func TestFlowChunksCoalesce(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(flowChunkEvent(eventThoughtChunk, "thin"))
	rec.apply(flowChunkEvent(eventThoughtChunk, "king"))
	rec.apply(flowChunkEvent(eventThoughtChunk, " done"))
	rec.apply(flowChunkEvent(eventMessageChunk, "hello"))
	delta := rec.flowSnapshot(0)
	steps := flowKind(delta, "step")
	messages := flowKind(delta, "message")
	if len(steps) != 1 {
		t.Fatalf("step nodes = %d, want 1", len(steps))
	}
	if len(messages) != 1 {
		t.Fatalf("message nodes = %d, want 1", len(messages))
	}
	if steps[0].Summary != "thinking done" {
		t.Fatalf("step summary = %q, want %q", steps[0].Summary, "thinking done")
	}
	if steps[0].Title != "Decided: thinking done" {
		t.Fatalf("step title = %q, want %q", steps[0].Title, "Decided: thinking done")
	}
	if steps[0].Label != "Decided: thinking done" {
		t.Fatalf("step label = %q, want %q", steps[0].Label, "Decided: thinking done")
	}
	if steps[0].Label == "thin" {
		t.Fatal("step label frozen at first chunk")
	}
	if messages[0].Summary != "hello" {
		t.Fatalf("message summary = %q, want hello", messages[0].Summary)
	}
	if messages[0].Title != "Replied: hello" {
		t.Fatalf("message title = %q, want Replied: hello", messages[0].Title)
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

func TestFlowToolTitleStaysAcrossUpdates(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{ToolCallID: "call-1", Name: "read", Status: acp.ToolStatusInProgress, RawInput: json.RawMessage(`{"path":"main.go"}`)}})
	first := flowKind(rec.flowSnapshot(0), "tool")
	if len(first) != 1 || first[0].Title != "Read main.go" {
		t.Fatalf("unexpected first tool %+v", first)
	}
	rec.apply(core.Event{Type: eventToolCallUpdate, Data: acp.ToolCallUpdate{ToolCallID: "call-1", Title: "different title", Status: acp.ToolStatusInProgress}})
	updated := flowKind(rec.flowSnapshot(0), "tool")
	if len(updated) != 1 {
		t.Fatalf("tool nodes = %d, want 1", len(updated))
	}
	if updated[0].Title != "Read main.go" {
		t.Fatalf("tool title = %q, want Read main.go", updated[0].Title)
	}
	if updated[0].Verb != "read" {
		t.Fatalf("tool verb = %q, want read", updated[0].Verb)
	}
}

func TestFlowCompletedRunUpdateDetectsFailure(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{ToolCallID: "call-1", Name: "bash", Status: acp.ToolStatusInProgress, RawInput: json.RawMessage(`{"command":"go test ./..."}`)}})
	first := flowKind(rec.flowSnapshot(0), "tool")
	if len(first) != 1 || first[0].Title != "Ran `go test ./...`" {
		t.Fatalf("unexpected first tool %+v", first)
	}
	rec.apply(core.Event{Type: eventToolCallUpdate, Data: acp.ToolCallUpdate{ToolCallID: "call-1", Status: acp.ToolStatusCompleted, RawOutput: json.RawMessage(`{"exitCode":1,"output":"FAIL\nmore"}`)}})
	updated := flowKind(rec.flowSnapshot(0), "tool")
	if len(updated) != 1 {
		t.Fatalf("tool nodes = %d, want 1", len(updated))
	}
	if updated[0].Status != "failed" {
		t.Fatalf("tool status = %q, want failed", updated[0].Status)
	}
	if !strings.HasPrefix(updated[0].Outcome, "failed (exit 1)") {
		t.Fatalf("tool outcome = %q, want prefix failed (exit 1)", updated[0].Outcome)
	}
	if updated[0].Title != "Ran `go test ./...`" {
		t.Fatalf("tool title = %q, want Ran `go test ./...`", updated[0].Title)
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
	if perms[0].Outcome != "waiting" {
		t.Fatalf("permission outcome = %q, want waiting", perms[0].Outcome)
	}
	tools := flowKind(delta, "tool")
	if len(tools) != 1 || perms[0].Group != tools[0].Group {
		t.Fatalf("permission group = %q, want tool group %q", perms[0].Group, tools[0].Group)
	}
	steps := flowKind(delta, "step")
	if len(steps) != 1 || perms[0].Group != steps[0].ID {
		t.Fatalf("permission group = %q, want step %q", perms[0].Group, steps[0].ID)
	}
	if decides := flowEdgeKind(delta, "decides"); len(decides) != 0 {
		t.Fatalf("decides edges = %d, want 0", len(decides))
	}
	rec.apply(core.Event{Type: eventPermissionResolved, Data: agent.PermissionResolved{RequestID: "perm-1", OptionID: "allow-once", Kind: acp.PermissionAllowOnce}})
	delta = rec.flowSnapshot(0)
	perms = flowKind(delta, "permission")
	if perms[0].Status != "ok" {
		t.Fatalf("permission status = %q, want ok", perms[0].Status)
	}
	if perms[0].Outcome != "allowed" {
		t.Fatalf("permission outcome = %q, want allowed", perms[0].Outcome)
	}
	if got := flowDetailValue(perms[0].Detail, "Result"); got != "allowed" {
		t.Fatalf("permission result = %q, want allowed", got)
	}
	tools = flowKind(delta, "tool")
	if got := flowDetailValue(tools[0].Detail, "Permission"); got != "allowed (Allow once)" {
		t.Fatalf("tool permission = %q, want allowed (Allow once)", got)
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
	tools := flowKind(next, "tool")
	if len(tools) != 1 || tools[0].Status != "ok" {
		t.Fatalf("unexpected delta tools %+v", tools)
	}
	if steps := flowKind(next, "step"); len(steps) != 1 {
		t.Fatalf("delta steps = %d, want 1", len(steps))
	}
	toolID := tools[0].ID
	rec.apply(flowToolEvent("call-2", "write", acp.ToolStatusCompleted))
	later := rec.flowSnapshot(next.Seq)
	tools = flowKind(later, "tool")
	if len(tools) != 1 {
		t.Fatalf("later delta tools = %d, want 1", len(tools))
	}
	if tools[0].ID == toolID {
		t.Fatalf("later delta reused node id %q", tools[0].ID)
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
	if len(turns) != 0 {
		t.Fatalf("turn nodes = %d, want 0", len(turns))
	}
	steps := flowKind(delta, "step")
	if len(steps) != 1 || steps[0].Status != "ok" || steps[0].End == nil {
		t.Fatalf("unexpected step nodes %+v", steps)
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

func TestFlowGroupsThoughtWithTools(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(flowChunkEvent(eventThoughtChunk, "The task is trivial, skip scouting. Ignore the rest."))
	rec.apply(flowToolEvent("call-1", "read file", acp.ToolStatusCompleted))
	rec.apply(flowToolEvent("call-2", "read file", acp.ToolStatusCompleted))
	rec.apply(flowToolEvent("call-3", "run tests", acp.ToolStatusCompleted))
	delta := rec.flowSnapshot(0)
	steps := flowKind(delta, "step")
	if len(steps) != 1 {
		t.Fatalf("step nodes = %d, want 1", len(steps))
	}
	if steps[0].Title != "Decided: The task is trivial, skip scouting" {
		t.Fatalf("step title = %q", steps[0].Title)
	}
	tools := flowKind(delta, "tool")
	if len(tools) != 3 {
		t.Fatalf("tool nodes = %d, want 3", len(tools))
	}
	toolIDs := map[string]bool{}
	for _, tool := range tools {
		if tool.Group != steps[0].ID {
			t.Fatalf("tool group = %q, want %q", tool.Group, steps[0].ID)
		}
		toolIDs[tool.ID] = true
	}
	for _, edge := range flowEdgeKind(delta, "next") {
		if toolIDs[edge.Target] {
			t.Fatalf("next edge points at tool %q", edge.Target)
		}
	}
	if steps[0].Outcome != "3 actions" {
		t.Fatalf("step outcome = %q, want 3 actions", steps[0].Outcome)
	}
}

func TestFlowMessageClosesStep(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(flowChunkEvent(eventThoughtChunk, "one"))
	rec.apply(flowToolEvent("call-1", "read file", acp.ToolStatusCompleted))
	rec.apply(flowChunkEvent(eventMessageChunk, "done"))
	delta := rec.flowSnapshot(0)
	steps := flowKind(delta, "step")
	if len(steps) != 1 || steps[0].End == nil || steps[0].Status != "ok" {
		t.Fatalf("unexpected step nodes %+v", steps)
	}
	messages := flowKind(delta, "message")
	if len(messages) != 1 || messages[0].Title != "Replied: done" {
		t.Fatalf("unexpected message nodes %+v", messages)
	}
	found := false
	for _, edge := range flowEdgeKind(delta, "next") {
		if edge.Source == steps[0].ID && edge.Target == messages[0].ID {
			found = true
		}
	}
	if !found {
		t.Fatal("missing next edge from step to message")
	}
}

func TestFlowSecondThoughtOpensStep(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(flowChunkEvent(eventThoughtChunk, "first"))
	rec.apply(flowToolEvent("call-1", "read file", acp.ToolStatusCompleted))
	rec.apply(flowChunkEvent(eventThoughtChunk, "second"))
	delta := rec.flowSnapshot(0)
	steps := flowKind(delta, "step")
	if len(steps) != 2 {
		t.Fatalf("step nodes = %d, want 2", len(steps))
	}
	if steps[0].End == nil || steps[0].Status != "ok" {
		t.Fatalf("first step not closed: %+v", steps[0])
	}
	if steps[1].Title != "Decided: second" {
		t.Fatalf("second step title = %q", steps[1].Title)
	}
	found := false
	for _, edge := range flowEdgeKind(delta, "next") {
		if edge.Source == steps[0].ID && edge.Target == steps[1].ID {
			found = true
		}
	}
	if !found {
		t.Fatal("missing next edge between steps")
	}
}

func TestFlowStepAggregatesFailure(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(flowChunkEvent(eventThoughtChunk, "plan"))
	rec.apply(flowToolEvent("call-1", "run tests", acp.ToolStatusPending))
	rec.apply(core.Event{Type: eventToolCallUpdate, Data: acp.ToolCallUpdate{ToolCallID: "call-1", Status: acp.ToolStatusFailed}})
	rec.apply(flowToolEvent("call-2", "read file", acp.ToolStatusCompleted))
	delta := rec.flowSnapshot(0)
	steps := flowKind(delta, "step")
	if len(steps) != 1 {
		t.Fatalf("step nodes = %d, want 1", len(steps))
	}
	if steps[0].Status != "failed" {
		t.Fatalf("step status = %q, want failed", steps[0].Status)
	}
	if steps[0].Outcome != "2 actions, 1 failed" {
		t.Fatalf("step outcome = %q, want 2 actions, 1 failed", steps[0].Outcome)
	}
}

func TestFlowTurnErrorCard(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(core.Event{Type: eventTurnStart, Data: agent.TurnStart{Mode: "code", Model: "m-one"}})
	rec.apply(core.Event{Type: eventTurnEnd, Data: agent.TurnEnd{StopReason: "error", ErrorMessage: "boom\nmore"}})
	delta := rec.flowSnapshot(0)
	if turns := flowKind(delta, "turn"); len(turns) != 0 {
		t.Fatalf("turn nodes = %d, want 0", len(turns))
	}
	errors := flowKind(delta, "error")
	if len(errors) != 1 {
		t.Fatalf("error nodes = %d, want 1", len(errors))
	}
	if errors[0].Title != "Turn failed: boom" || errors[0].Verb != "error" || errors[0].Status != "failed" {
		t.Fatalf("unexpected error node %+v", errors[0])
	}
}

func TestFlowStageTurnDetail(t *testing.T) {
	rec := flowRecord(t)
	rec.apply(flowStageEvent(0, "research"))
	rec.apply(core.Event{Type: eventTurnStart, Data: agent.TurnStart{Mode: "code", Model: "m-one", Cwd: "/tmp/flowtest"}})
	delta := rec.flowSnapshot(0)
	stages := flowKind(delta, "stage")
	if len(stages) != 1 {
		t.Fatalf("stage nodes = %d, want 1", len(stages))
	}
	if got := flowDetailValue(stages[0].Detail, "Model"); got != "m-one" {
		t.Fatalf("stage model = %q, want m-one", got)
	}
	if got := flowDetailValue(stages[0].Detail, "Mode"); got != "code" {
		t.Fatalf("stage mode = %q, want code", got)
	}
}
