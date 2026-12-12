package webui

import (
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

var maxFlowNodes = 5000

const (
	maxFlowField = 16 << 10
	maxFlowLabel = 80
)

type flowField struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Mono  bool   `json:"mono,omitempty"`
}

type flowNode struct {
	ID      string      `json:"id"`
	Kind    string      `json:"kind"`
	Label   string      `json:"label"`
	Parent  string      `json:"parent,omitempty"`
	Status  string      `json:"status"`
	Seq     uint64      `json:"seq"`
	Order   int         `json:"order"`
	Start   time.Time   `json:"start"`
	End     *time.Time  `json:"end,omitempty"`
	Summary string      `json:"summary,omitempty"`
	Detail  []flowField `json:"detail,omitempty"`
}

type flowEdge struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Target string `json:"target"`
	Kind   string `json:"kind"`
	Label  string `json:"label,omitempty"`
	Seq    uint64 `json:"seq"`
	Order  int    `json:"order"`
}

type flowDelta struct {
	RunID     string     `json:"runId"`
	Seq       uint64     `json:"seq"`
	Ended     bool       `json:"ended"`
	Failed    bool       `json:"failed"`
	Truncated int        `json:"truncated"`
	Activity  string     `json:"activity"`
	Nodes     []flowNode `json:"nodes"`
	Edges     []flowEdge `json:"edges"`
}

func clipFlow(text string) string {
	if len(text) <= maxFlowField {
		return text
	}
	cut := maxFlowField
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "\n… (truncated)"
}

func flowLabel(text string) string {
	text = strings.TrimSpace(text)
	if idx := strings.IndexByte(text, '\n'); idx >= 0 {
		text = strings.TrimSpace(text[:idx])
	}
	if len(text) <= maxFlowLabel {
		return text
	}
	cut := maxFlowLabel
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…"
}

func flowTime(at time.Time) *time.Time {
	value := at
	return &value
}

func flowFieldValue(label, value string, mono bool) []flowField {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return []flowField{{Label: label, Value: clipFlow(value), Mono: mono}}
}

func setFlowField(detail []flowField, label, value string, mono bool) []flowField {
	value = strings.TrimSpace(value)
	if value == "" {
		return detail
	}
	for i := range detail {
		if detail[i].Label == label {
			detail[i].Value = clipFlow(value)
			detail[i].Mono = mono
			return detail
		}
	}
	return append(detail, flowField{Label: label, Value: clipFlow(value), Mono: mono})
}

type flowBuilder struct {
	nodes       map[string]*flowNode
	edges       map[string]*flowEdge
	order       int
	edgeOrder   int
	truncated   int
	finalSeq    uint64
	runNode     string
	curStage    string
	curStageNum int
	stageVisits map[string]int
	last        string
	chunk       *flowNode
	chunkKind   string
	turn        string
	check       string
	tools       map[string]string
	perms       map[string]string
	lastVerdict map[string]string
	activity    string
}

func newFlowBuilder(runID, task string, started time.Time) *flowBuilder {
	b := &flowBuilder{
		nodes:       map[string]*flowNode{},
		edges:       map[string]*flowEdge{},
		stageVisits: map[string]int{},
		tools:       map[string]string{},
		perms:       map[string]string{},
		lastVerdict: map[string]string{},
		runNode:     "run",
	}
	label := flowLabel(task)
	summary := strings.TrimSpace(task)
	if summary == "" {
		summary = runID
	}
	if label == "" {
		label = runID
	}
	b.nodes[b.runNode] = &flowNode{ID: b.runNode, Kind: "run", Label: label, Status: "running", Seq: 1, Start: started, Summary: clipFlow(summary)}
	return b
}

func (b *flowBuilder) nextOrder() int {
	b.order++
	return b.order
}

func (b *flowBuilder) addEdge(id, source, target, kind, label string, seq uint64) {
	if b == nil {
		return
	}
	if edge, ok := b.edges[id]; ok {
		edge.Label = label
		edge.Seq = seq
		return
	}
	b.edgeOrder++
	b.edges[id] = &flowEdge{ID: id, Source: source, Target: target, Kind: kind, Label: label, Seq: seq, Order: b.edgeOrder}
}

func (b *flowBuilder) enterStage(seq uint64, at time.Time, num int, name string) {
	if b == nil {
		return
	}
	if b.curStage != "" && b.curStageNum == num {
		return
	}
	if len(b.nodes) >= maxFlowNodes {
		b.truncated++
		return
	}
	name = strings.TrimSpace(name)
	if name == "" && num >= 0 && num < len(workflow.StageNames) {
		name = workflow.StageNames[num]
	}
	if name == "" {
		name = "stage " + strconv.Itoa(num)
	}
	key := strconv.Itoa(num)
	b.stageVisits[key]++
	visit := b.stageVisits[key]
	label := name
	if visit > 1 {
		label = name + " #" + strconv.Itoa(visit)
	}
	id := "stage-" + key + "-" + strconv.Itoa(visit)
	previous := b.curStage
	if previous != "" {
		if node := b.nodes[previous]; node != nil {
			node.Status = "ok"
			node.End = flowTime(at)
			node.Seq = seq
		}
	}
	b.nodes[id] = &flowNode{ID: id, Kind: "stage", Label: label, Parent: b.runNode, Status: "running", Seq: seq, Order: b.nextOrder(), Start: at}
	if previous != "" {
		b.addEdge("handoff-"+previous+"-"+id, previous, id, "handoff", b.lastVerdict[previous], seq)
	}
	b.curStage = id
	b.curStageNum = num
	b.last = ""
	b.chunk = nil
	b.chunkKind = ""
}

func (b *flowBuilder) addStep(seq uint64, at time.Time, kind, label, status, summary string, detail []flowField) *flowNode {
	if b == nil {
		return nil
	}
	if len(b.nodes) >= maxFlowNodes {
		b.truncated++
		return nil
	}
	parent := b.curStage
	if parent == "" {
		parent = b.runNode
	}
	id := kind + "-" + strconv.Itoa(b.nextOrder())
	node := &flowNode{ID: id, Kind: kind, Label: label, Parent: parent, Status: status, Seq: seq, Order: b.order, Start: at, Summary: clipFlow(strings.TrimSpace(summary)), Detail: detail}
	b.nodes[id] = node
	if b.last != "" {
		if previous := b.nodes[b.last]; previous != nil && previous.Parent == parent {
			b.addEdge("next-"+b.last+"-"+id, b.last, id, "next", "", seq)
		}
	}
	b.last = id
	return node
}

func (b *flowBuilder) resetChunk(seq uint64, at time.Time) {
	if b == nil || b.chunk == nil {
		return
	}
	b.chunk.Status = "ok"
	b.chunk.End = flowTime(at)
	b.chunk.Seq = seq
	b.chunk = nil
	b.chunkKind = ""
}

func (b *flowBuilder) appendChunk(seq uint64, at time.Time, kind, text string) {
	if b == nil {
		return
	}
	if b.chunk != nil && b.chunkKind == kind {
		b.chunk.Summary = clipFlow(b.chunk.Summary + text)
		b.chunk.Label = flowLabel(b.chunk.Summary)
		b.chunk.Seq = seq
		b.chunk.End = nil
		return
	}
	b.resetChunk(seq, at)
	node := b.addStep(seq, at, kind, flowLabel(text), "running", text, nil)
	if node == nil {
		return
	}
	b.chunk = node
	b.chunkKind = kind
}

func flowToolStatus(status string) string {
	switch status {
	case "", "pending", "in_progress":
		return "running"
	case "completed":
		return "ok"
	case "failed":
		return "failed"
	default:
		return status
	}
}

func flowToolLabel(value toolCallData) string {
	for _, candidate := range []string{value.Title, value.Name, value.Kind} {
		if strings.TrimSpace(candidate) != "" {
			return flowLabel(candidate)
		}
	}
	return "tool call"
}

func flowToolLocations(value toolCallData) string {
	parts := make([]string, 0, len(value.Locations))
	for _, location := range value.Locations {
		if strings.TrimSpace(location.Path) == "" {
			continue
		}
		if location.Line != nil {
			parts = append(parts, location.Path+":"+strconv.Itoa(*location.Line))
			continue
		}
		parts = append(parts, location.Path)
	}
	return strings.Join(parts, "\n")
}

func flowToolDetail(detail []flowField, value toolCallData) []flowField {
	if value.Kind != "" {
		detail = setFlowField(detail, "Tool kind", value.Kind, false)
	}
	if value.Status != "" {
		detail = setFlowField(detail, "Tool status", value.Status, false)
	}
	detail = setFlowField(detail, "Locations", flowToolLocations(value), true)
	if value.RawInput != nil {
		if command := toolCommand(value.RawInput); command != "" {
			detail = setFlowField(detail, "Command", command, true)
		}
		if input := toolInput(value.RawInput); input != "" {
			detail = setFlowField(detail, "Input", input, true)
		}
	}
	if value.RawOutput != nil {
		if output := toolOutput(value.RawOutput); output != "" {
			detail = setFlowField(detail, "Output", output, true)
		}
	}
	chunks := make([]string, 0, len(value.Content))
	for _, content := range value.Content {
		if content.Content != nil && content.Content.Text != "" {
			chunks = append(chunks, content.Content.Text)
		}
	}
	if len(chunks) > 0 {
		detail = setFlowField(detail, "Output", strings.Join(chunks, "\n"), true)
	}
	return detail
}

func (b *flowBuilder) applyTool(seq uint64, at time.Time, value toolCallData) {
	if b == nil {
		return
	}
	status := flowToolStatus(value.Status)
	if value.ToolCallID != "" {
		if id, ok := b.tools[value.ToolCallID]; ok {
			if node := b.nodes[id]; node != nil {
				node.Status = status
				node.Seq = seq
				if label := flowToolLabel(value); label != "" {
					node.Label = label
				}
				node.Detail = flowToolDetail(node.Detail, value)
				if status == "ok" || status == "failed" {
					node.End = flowTime(at)
				}
				if status == "failed" {
					if output := flowDetailValue(node.Detail, "Output"); output != "" {
						node.Summary = clipFlow(output)
					}
				}
				b.activity = "Tool " + node.Label
				return
			}
		}
	}
	node := b.addStep(seq, at, "tool", flowToolLabel(value), status, "", flowToolDetail(nil, value))
	if node != nil {
		if status == "ok" || status == "failed" {
			node.End = flowTime(at)
		}
		if value.ToolCallID != "" {
			b.tools[value.ToolCallID] = node.ID
		}
	}
	b.activity = "Tool " + flowToolLabel(value)
}

func flowDetailValue(detail []flowField, label string) string {
	for _, field := range detail {
		if field.Label == label {
			return field.Value
		}
	}
	return ""
}

func (b *flowBuilder) permissionPrompt(seq uint64, at time.Time, value permissionPromptData) {
	if b == nil {
		return
	}
	label := flowLabel(value.ToolCall.Title)
	if label == "" {
		label = flowLabel(value.ToolCall.Name)
	}
	if label == "" {
		label = "Permission required"
	}
	detail := flowFieldValue("Kind", value.ToolCall.Kind, false)
	names := make([]string, 0, len(value.Options))
	for _, option := range value.Options {
		names = append(names, option.Name)
	}
	detail = setFlowField(detail, "Options", strings.Join(names, "\n"), false)
	node := b.addStep(seq, at, "permission", label, "waiting", "", detail)
	if node == nil {
		return
	}
	if value.RequestID != "" {
		b.perms[value.RequestID] = node.ID
	}
	if value.ToolCall.ToolCallID != "" {
		if toolID, ok := b.tools[value.ToolCall.ToolCallID]; ok {
			b.addEdge("decides-"+node.ID+"-"+toolID, node.ID, toolID, "decides", "", seq)
		}
	}
	b.activity = "Waiting for permission"
}

func (b *flowBuilder) permissionResolved(seq uint64, at time.Time, value permissionResolvedData) {
	if b == nil {
		return
	}
	id, ok := b.perms[value.RequestID]
	if !ok {
		return
	}
	delete(b.perms, value.RequestID)
	node := b.nodes[id]
	if node == nil {
		return
	}
	status := "ok"
	if value.Cancelled || value.OptionID == "" {
		status = "rejected"
	}
	node.Status = status
	node.End = flowTime(at)
	node.Seq = seq
	node.Detail = setFlowField(node.Detail, "Result", value.OptionID, false)
	if value.Cancelled {
		node.Detail = setFlowField(node.Detail, "Result", "cancelled", false)
	}
	b.activity = "Permission resolved"
}

func (b *flowBuilder) startTurn(seq uint64, at time.Time, value turnStartData) {
	if b == nil {
		return
	}
	detail := flowFieldValue("Model", value.Model, false)
	detail = setFlowField(detail, "Mode", value.Mode, false)
	detail = setFlowField(detail, "Cwd", value.Cwd, true)
	label := "Turn"
	if strings.TrimSpace(value.Model) != "" {
		label = "Turn · " + flowLabel(value.Model)
	}
	node := b.addStep(seq, at, "turn", label, "running", "", detail)
	if node != nil {
		b.turn = node.ID
	}
	b.activity = "Turn started"
}

func (b *flowBuilder) endTurn(seq uint64, at time.Time, value turnEndData) {
	if b == nil {
		return
	}
	status := "ok"
	if strings.TrimSpace(value.ErrorMessage) != "" {
		status = "failed"
	}
	id := b.turn
	b.turn = ""
	var node *flowNode
	if id != "" {
		node = b.nodes[id]
	}
	if node == nil {
		detail := flowFieldValue("Stop", value.StopReason, false)
		detail = setFlowField(detail, "Error", value.ErrorMessage, false)
		node = b.addStep(seq, at, "turn", "Turn", status, value.ErrorMessage, detail)
		if node != nil {
			node.End = flowTime(at)
		}
		b.activity = "Turn ended"
		return
	}
	node.Status = status
	node.Seq = seq
	node.End = flowTime(at)
	node.Detail = setFlowField(node.Detail, "Stop", value.StopReason, false)
	if strings.TrimSpace(value.ErrorMessage) != "" {
		node.Detail = setFlowField(node.Detail, "Error", value.ErrorMessage, true)
		node.Summary = clipFlow(value.ErrorMessage)
	}
	b.activity = "Turn ended"
}

func verdictStatus(verdict string) string {
	lower := strings.ToLower(verdict)
	if strings.Contains(lower, "fail") || strings.Contains(lower, "reject") {
		return "failed"
	}
	return "ok"
}

func (b *flowBuilder) apply(seq uint64, at time.Time, evType string, data any) {
	if b == nil {
		return
	}
	if evType != eventMessageChunk && evType != eventThoughtChunk {
		b.resetChunk(seq, at)
	}
	switch value := data.(type) {
	case stageUpdateData:
		b.enterStage(seq, at, value.Stage, value.Name)
	case sessionStartData:
		b.enterStage(seq, at, value.Stage, value.Name)
	case textChunkData:
		kind := "message"
		if evType == eventThoughtChunk {
			kind = "thought"
		}
		b.appendChunk(seq, at, kind, value.Content.Text)
	case toolCallData:
		b.applyTool(seq, at, value)
	case permissionPromptData:
		b.permissionPrompt(seq, at, value)
	case permissionResolvedData:
		b.permissionResolved(seq, at, value)
	case turnStartData:
		b.startTurn(seq, at, value)
	case turnEndData:
		b.endTurn(seq, at, value)
	case uiRequestData:
		detail := flowFieldValue("Kind", value.Kind, false)
		detail = setFlowField(detail, "Options", strings.Join(value.Options, "\n"), false)
		detail = setFlowField(detail, "Content", value.Content, true)
		label := flowLabel(value.Title)
		if label == "" {
			label = "Input requested"
		}
		if node := b.addStep(seq, at, "ui", label, "waiting", value.Content, detail); node != nil {
			if value.RequestID != "" {
				b.perms[value.RequestID] = node.ID
			}
		}
		b.activity = "Waiting for input"
	case planData:
		lines := make([]string, 0, len(value.Entries))
		for _, entry := range value.Entries {
			lines = append(lines, "["+entry.Status+"] "+entry.Content)
		}
		detail := flowFieldValue("Steps", strings.Join(lines, "\n"), true)
		b.addStep(seq, at, "plan", "Execution plan", "ok", strconv.Itoa(len(value.Entries))+" steps", detail)
		b.activity = "Plan updated"
	case checkStartedData:
		detail := flowFieldValue("Scope", value.Scope, false)
		detail = setFlowField(detail, "Checks", strings.Join(value.Checks, "\n"), true)
		if node := b.addStep(seq, at, "check", "Checks", "running", value.Scope, detail); node != nil {
			b.check = node.ID
		}
		b.activity = "Running checks"
	case checkFinishedData:
		status := "ok"
		if value.Failed > 0 {
			status = "failed"
		}
		summary := strconv.Itoa(value.Passed) + " passed, " + strconv.Itoa(value.Failed) + " failed"
		detail := flowFieldValue("Passed", strconv.Itoa(value.Passed), false)
		detail = setFlowField(detail, "Failed", strconv.Itoa(value.Failed), false)
		detail = setFlowField(detail, "New", strconv.Itoa(value.New), false)
		detail = setFlowField(detail, "Unknown", strconv.Itoa(value.Unknown), false)
		detail = setFlowField(detail, "Fixed", strconv.Itoa(value.Fixed), false)
		detail = setFlowField(detail, "Flaky", strconv.Itoa(value.Flaky), false)
		detail = setFlowField(detail, "ID", value.ID, false)
		id := b.check
		b.check = ""
		var node *flowNode
		if id != "" {
			node = b.nodes[id]
		}
		if node == nil {
			node = b.addStep(seq, at, "check", "Checks", status, summary, detail)
		} else {
			node.Status = status
			node.Seq = seq
			node.Summary = clipFlow(summary)
			node.Detail = detail
		}
		if node != nil {
			node.End = flowTime(at)
		}
		b.activity = "Checks finished"
	case verdictData:
		status := verdictStatus(value.Verdict)
		detail := flowFieldValue("Reason", value.Reason, false)
		detail = setFlowField(detail, "Stage", value.Stage, false)
		label := "Verdict: " + flowLabel(value.Verdict)
		b.addStep(seq, at, "verdict", label, status, value.Reason, detail)
		if b.curStage != "" {
			b.lastVerdict[b.curStage] = value.Verdict
		}
		b.activity = label
	case outputRejectedData:
		detail := flowFieldValue("Violations", strings.Join(value.Violations, "\n"), true)
		detail = setFlowField(detail, "Stage", value.Stage, false)
		b.addStep(seq, at, "output", "Output rejected", "failed", strings.Join(value.Violations, "\n"), detail)
		b.activity = "Output rejected"
	case outputAcceptedData:
		detail := flowFieldValue("Path", value.Path, true)
		detail = setFlowField(detail, "Outcome", value.Outcome, false)
		detail = setFlowField(detail, "Stage", value.Stage, false)
		b.addStep(seq, at, "output", "Output accepted", "ok", value.Path, detail)
		b.activity = "Output accepted"
	case evidenceReportData:
		detail := flowFieldValue("Reasons", strings.Join(value.Reasons, "\n"), false)
		detail = setFlowField(detail, "Unverified", strings.Join(value.Unverified, "\n"), true)
		detail = setFlowField(detail, "Stage", value.Stage, false)
		b.addStep(seq, at, "evidence", "Evidence report", "ok", strings.Join(value.Reasons, "\n"), detail)
		b.activity = "Evidence report"
	case policyViolationData:
		detail := flowFieldValue("Reason", value.Reason, false)
		detail = setFlowField(detail, "Tool", flowToolLabel(value.ToolCall), false)
		b.addStep(seq, at, "policy", "Policy violation", "failed", value.Reason, detail)
		b.activity = "Policy violation"
	case agentFallbackData:
		detail := flowFieldValue("Agent", value.Agent, false)
		detail = setFlowField(detail, "Reason", value.Reason, false)
		detail = setFlowField(detail, "Log", value.LogFile, true)
		b.addStep(seq, at, "fallback", "Agent fallback: "+flowLabel(value.Agent), "info", value.Reason, detail)
		b.activity = "Agent fallback"
	case errorData:
		b.addStep(seq, at, "error", "Agent error", "failed", value.Message, flowFieldValue("Message", value.Message, false))
		b.activity = "Agent error"
	case bridgeRejectData:
		b.addStep(seq, at, "notice", "Bridge rejected", "info", value.Reason, flowFieldValue("Reason", value.Reason, false))
		b.activity = "Bridge rejected"
	case knowledgeIndexedData:
		detail := flowFieldValue("Chunks", strconv.Itoa(value.Chunks), false)
		detail = setFlowField(detail, "Entities", strconv.Itoa(value.Entities), false)
		b.addStep(seq, at, "notice", "Knowledge indexed", "info", "", detail)
		b.activity = "Knowledge indexed"
	case knowledgeFailedData:
		b.addStep(seq, at, "notice", "Knowledge indexing failed", "failed", value.Error, flowFieldValue("Error", value.Error, true))
		b.activity = "Knowledge indexing failed"
	case widgetData:
		lines := strings.Join(value.Lines, "\n")
		b.addStep(seq, at, "notice", "Widget: "+flowLabel(value.Key), "info", lines, flowFieldValue("Lines", lines, true))
		b.activity = "Widget " + value.Key
	case rawEventData:
		b.addStep(seq, at, "notice", "Event: "+flowLabel(value.Type), "info", value.Raw, flowFieldValue("Raw", value.Raw, true))
		b.activity = "Event " + value.Type
	case notifyData:
		if path, ok := workflowCompletePath(value.Message); ok {
			b.addStep(seq, at, "end", "Workflow complete", "ok", path, flowFieldValue("Path", path, true))
			b.activity = "Workflow complete"
			return
		}
		status := "info"
		if value.Level == "error" {
			status = "failed"
		}
		b.addStep(seq, at, "notice", flowLabel(value.Message), status, value.Message, flowFieldValue("Level", value.Level, false))
		b.activity = value.Message
	case usageData:
		b.activity = "Usage " + strconv.FormatInt(value.Used, 10)
		if value.Size > 0 {
			b.activity += "/" + strconv.FormatInt(value.Size, 10)
		}
	case statusData:
		b.activity = flowLabel(value.Key + ": " + value.Text)
	case modelUpdateData:
		b.activity = "Model " + flowLabel(value.Model)
	case effortUpdateData:
		b.activity = "Effort " + flowLabel(value.Effort)
	case toolsUpdateData:
		b.activity = strconv.Itoa(len(value.Tools)) + " tools"
	case modeUpdateData:
		b.activity = "Mode " + flowLabel(value.ModeID)
	}
}

func (b *flowBuilder) finish(seq uint64, failed bool) {
	if b == nil {
		return
	}
	at := time.Now()
	stamp := seq + 1
	b.finalSeq = stamp
	status := "ok"
	if failed {
		status = "failed"
	}
	b.resetChunk(stamp, at)
	if node := b.nodes[b.runNode]; node != nil {
		node.Status = status
		node.Seq = stamp
		node.End = flowTime(at)
	}
	for _, node := range b.nodes {
		if node == nil {
			continue
		}
		switch node.Kind {
		case "tool", "turn", "check":
			if node.Status == "running" {
				node.Status = status
				node.Seq = stamp
				node.End = flowTime(at)
			}
		case "permission", "ui":
			if node.Status == "waiting" {
				node.Status = "rejected"
				node.Seq = stamp
				node.End = flowTime(at)
				node.Detail = setFlowField(node.Detail, "Result", "cancelled", false)
			}
		}
	}
	if b.curStage != "" {
		if node := b.nodes[b.curStage]; node != nil && node.Status == "running" {
			node.Status = status
			node.Seq = stamp
			node.End = flowTime(at)
		}
	}
	b.turn = ""
	b.check = ""
	b.chunk = nil
	b.chunkKind = ""
	b.activity = "Completed"
	if failed {
		b.activity = "Failed"
	}
}

func (b *flowBuilder) delta(since uint64, runID string, seq uint64, ended, failed bool) flowDelta {
	result := flowDelta{RunID: runID, Seq: seq, Ended: ended, Failed: failed}
	if b == nil {
		return result
	}
	if b.finalSeq > result.Seq {
		result.Seq = b.finalSeq
	}
	result.Truncated = b.truncated
	result.Activity = b.activity
	nodes := make([]flowNode, 0, len(b.nodes))
	for _, node := range b.nodes {
		if node.Seq <= since {
			continue
		}
		copied := *node
		if len(node.Detail) > 0 {
			copied.Detail = append([]flowField(nil), node.Detail...)
		}
		nodes = append(nodes, copied)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Order < nodes[j].Order })
	edges := make([]flowEdge, 0, len(b.edges))
	for _, edge := range b.edges {
		if edge.Seq <= since {
			continue
		}
		edges = append(edges, *edge)
	}
	sort.Slice(edges, func(i, j int) bool { return edges[i].Order < edges[j].Order })
	result.Nodes = nodes
	result.Edges = edges
	return result
}
