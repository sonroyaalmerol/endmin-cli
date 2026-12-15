package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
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
	Title   string      `json:"title,omitempty"`
	Outcome string      `json:"outcome,omitempty"`
	Verb    string      `json:"verb,omitempty"`
	Group   string      `json:"group,omitempty"`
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
	nodes         map[string]*flowNode
	edges         map[string]*flowEdge
	order         int
	edgeOrder     int
	truncated     int
	finalSeq      uint64
	runNode       string
	curStage      string
	curStageNum   int
	stageVisits   map[string]int
	last          string
	chunk         *flowNode
	chunkKind     string
	check         string
	tools         map[string]string
	perms         map[string]string
	permTool      map[string]string
	permOptions   map[string][]permissionOptionData
	step          string
	stepHasAction bool
	stepChildren  map[string][]string
	lastVerdict   map[string]string
	activity      string
}

func newFlowBuilder(runID, task string, started time.Time) *flowBuilder {
	b := &flowBuilder{
		nodes:        map[string]*flowNode{},
		edges:        map[string]*flowEdge{},
		stageVisits:  map[string]int{},
		tools:        map[string]string{},
		perms:        map[string]string{},
		permTool:     map[string]string{},
		permOptions:  map[string][]permissionOptionData{},
		stepChildren: map[string][]string{},
		lastVerdict:  map[string]string{},
		runNode:      "run",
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
	b.closeStep(seq, at)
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
	previousLabel := ""
	verdict := ""
	if previous != "" {
		if node := b.nodes[previous]; node != nil {
			node.Status = "ok"
			node.End = flowTime(at)
			node.Seq = seq
			previousLabel = node.Label
			verdict = b.lastVerdict[previous]
			node.Outcome = verdict
		}
	}
	var detail []flowField
	if previous != "" {
		from := previousLabel
		if verdict != "" {
			from += " (verdict: " + verdict + ")"
		}
		detail = flowFieldValue("From", from, false)
	}
	node := &flowNode{ID: id, Kind: "stage", Label: label, Parent: b.runNode, Status: "running", Seq: seq, Order: b.nextOrder(), Start: at, Detail: detail}
	node.Verb = "stage"
	setTitle(node, label)
	b.nodes[id] = node
	if previous != "" {
		kind := "handoff"
		if num < b.curStageNum {
			kind = "loop"
		}
		b.addEdge("handoff-"+previous+"-"+id, previous, id, kind, verdict, seq)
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

func setTitle(node *flowNode, title string) {
	if node == nil {
		return
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return
	}
	node.Title = clipRunes(title, maxToolTitle)
	node.Label = flowLabel(node.Title)
}

func (b *flowBuilder) addChild(seq uint64, at time.Time, kind, status, summary string, detail []flowField) *flowNode {
	return b.addChildTo(b.step, seq, at, kind, status, summary, detail)
}

func (b *flowBuilder) addChildTo(group string, seq uint64, at time.Time, kind, status, summary string, detail []flowField) *flowNode {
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
	node := &flowNode{ID: id, Kind: kind, Parent: parent, Group: group, Status: status, Seq: seq, Order: b.order, Start: at, Summary: clipFlow(strings.TrimSpace(summary)), Detail: detail}
	b.nodes[id] = node
	if group != "" {
		b.stepChildren[group] = append(b.stepChildren[group], id)
	}
	return node
}

func (b *flowBuilder) openStep(seq uint64, at time.Time) *flowNode {
	if b == nil {
		return nil
	}
	if b.step != "" {
		return b.nodes[b.step]
	}
	node := b.addStep(seq, at, "step", "", "running", "", nil)
	if node == nil {
		return nil
	}
	node.Verb = "think"
	b.step = node.ID
	b.stepHasAction = false
	b.chunk = nil
	b.chunkKind = ""
	return node
}

func (b *flowBuilder) closeStep(seq uint64, at time.Time) {
	if b == nil || b.step == "" {
		return
	}
	id := b.step
	if b.chunk != nil && b.chunk.ID == id {
		b.chunk = nil
		b.chunkKind = ""
	}
	b.refreshStepID(id, seq)
	if node := b.nodes[id]; node != nil {
		if node.Status == "running" {
			node.Status = "ok"
		}
		node.End = flowTime(at)
		node.Seq = seq
	}
	b.step = ""
	b.stepHasAction = false
}

func (b *flowBuilder) refreshStep(seq uint64) {
	if b == nil || b.step == "" {
		return
	}
	b.refreshStepID(b.step, seq)
}

func (b *flowBuilder) refreshStepID(id string, seq uint64) {
	if b == nil || id == "" {
		return
	}
	node := b.nodes[id]
	if node == nil {
		return
	}
	streaming := b.chunk != nil && b.chunk.ID == id && b.chunkKind == "thought" && b.chunk.End == nil
	status := "ok"
	running := streaming
	actions := 0
	failed := 0
	counts := map[string]int{}
	for _, childID := range b.stepChildren[id] {
		child := b.nodes[childID]
		if child == nil {
			continue
		}
		switch child.Kind {
		case "tool", "permission":
			actions++
			verb := child.Verb
			if verb == "" {
				verb = "tool"
			}
			counts[verb]++
		}
		switch child.Status {
		case "running", "waiting":
			running = true
		case "failed":
			failed++
		}
	}
	if running {
		status = "running"
	} else if failed > 0 {
		status = "failed"
	}
	node.Status = status
	node.Seq = seq
	if actions > 0 {
		outcome := strconv.Itoa(actions) + " actions"
		if failed > 0 {
			outcome += ", " + strconv.Itoa(failed) + " failed"
		}
		node.Outcome = outcome
	}
	if !strings.HasPrefix(node.Title, "Decided:") {
		if aggregate := stepAggregate(counts); aggregate != "" {
			setTitle(node, aggregate)
		}
	}
}

func stepAggregate(counts map[string]int) string {
	order := []string{"read", "list", "search", "run", "edit", "write", "delete", "fetch", "web", "workflow", "permission", "mcp", "tool"}
	parts := make([]string, 0, len(counts))
	for _, verb := range order {
		count := counts[verb]
		if count == 0 {
			continue
		}
		part := stepPhrase(verb, count)
		if len(parts) > 0 {
			part = lowerFirst(part)
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, ", ")
}

func stepPhrase(verb string, count int) string {
	plural := "s"
	if count == 1 {
		plural = ""
	}
	switch verb {
	case "read":
		return fmt.Sprintf("Read %d file%s", count, plural)
	case "list":
		return fmt.Sprintf("Listed %d path%s", count, plural)
	case "search":
		return fmt.Sprintf("Searched %d time%s", count, plural)
	case "run":
		return fmt.Sprintf("Ran %d command%s", count, plural)
	case "edit":
		return fmt.Sprintf("Edited %d file%s", count, plural)
	case "write":
		return fmt.Sprintf("Wrote %d file%s", count, plural)
	case "delete":
		return fmt.Sprintf("Deleted %d file%s", count, plural)
	case "fetch":
		return fmt.Sprintf("Fetched %d URL%s", count, plural)
	case "web":
		return fmt.Sprintf("Searched the web %d time%s", count, plural)
	case "workflow":
		return fmt.Sprintf("Handed off %d time%s", count, plural)
	case "permission":
		return fmt.Sprintf("Asked for permission %d time%s", count, plural)
	case "mcp":
		return fmt.Sprintf("Called %d tool%s", count, plural)
	default:
		return fmt.Sprintf("Called %d tool%s", count, plural)
	}
}

func (b *flowBuilder) resetChunk(seq uint64, at time.Time) {
	if b == nil || b.chunk == nil {
		return
	}
	if b.chunkKind == "thought" && b.step == b.chunk.ID {
		id := b.chunk.ID
		b.chunk = nil
		b.chunkKind = ""
		b.refreshStepID(id, seq)
		return
	}
	b.chunk.Status = "ok"
	b.chunk.End = flowTime(at)
	b.chunk.Seq = seq
	b.chunk = nil
	b.chunkKind = ""
}

func (b *flowBuilder) appendThought(seq uint64, at time.Time, text string) {
	if b == nil {
		return
	}
	if b.chunk != nil && b.chunkKind != "thought" {
		b.resetChunk(seq, at)
	}
	if b.chunk != nil && b.chunkKind == "thought" && b.step != "" && b.chunk.ID == b.step {
		b.chunk.Summary = clipFlow(b.chunk.Summary + text)
		setThoughtTitle(b.chunk)
		b.chunk.Seq = seq
		b.chunk.End = nil
		b.refreshStepID(b.step, seq)
		return
	}
	if b.step != "" && b.stepHasAction {
		b.closeStep(seq, at)
	}
	node := b.nodes[b.step]
	if node == nil {
		node = b.openStep(seq, at)
	}
	if node == nil {
		return
	}
	node.Summary = clipFlow(strings.TrimSpace(text))
	node.Status = "running"
	node.End = nil
	node.Seq = seq
	b.chunk = node
	b.chunkKind = "thought"
	setThoughtTitle(node)
}

func setThoughtTitle(node *flowNode) {
	if node == nil {
		return
	}
	sentence := firstSentence(node.Summary, maxToolTitle)
	if sentence == "" {
		return
	}
	setTitle(node, "Decided: "+sentence)
}

func (b *flowBuilder) appendMessage(seq uint64, at time.Time, text string) {
	if b == nil {
		return
	}
	if b.chunk != nil && b.chunkKind != "message" {
		b.resetChunk(seq, at)
	}
	if b.chunk != nil && b.chunkKind == "message" {
		b.chunk.Summary = clipFlow(b.chunk.Summary + text)
		setTitle(b.chunk, "Replied: "+firstSentence(b.chunk.Summary, maxToolTitle))
		b.chunk.Seq = seq
		b.chunk.End = nil
		return
	}
	b.closeStep(seq, at)
	node := b.addStep(seq, at, "message", "", "running", text, nil)
	if node == nil {
		return
	}
	node.Verb = "say"
	setTitle(node, "Replied: "+firstSentence(text, maxToolTitle))
	b.chunk = node
	b.chunkKind = "message"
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
	verb, title := describeTool(value)
	if value.ToolCallID != "" {
		if id, ok := b.tools[value.ToolCallID]; ok {
			if node := b.nodes[id]; node != nil {
				if node.Title == "" || strings.TrimSpace(value.Name) != "" || len(value.RawInput) > 0 {
					if verb != "" {
						node.Verb = verb
					}
					if title != "" {
						setTitle(node, title)
					}
				}
				effectiveVerb := node.Verb
				if effectiveVerb == "" {
					effectiveVerb = verb
				}
				outcome, autoFailed := toolOutcome(value, effectiveVerb)
				if autoFailed && status != "failed" {
					status = "failed"
				}
				node.Status = status
				node.Seq = seq
				node.Detail = flowToolDetail(node.Detail, value)
				if outcome != "" {
					node.Outcome = outcome
				}
				if status == "ok" || status == "failed" {
					node.End = flowTime(at)
				}
				if status == "failed" {
					if output := flowDetailValue(node.Detail, "Output"); output != "" {
						node.Summary = clipFlow(output)
					}
				}
				if node.Group != "" {
					b.refreshStepID(node.Group, seq)
				}
				b.activity = node.Title
				return
			}
		}
	}
	outcome, autoFailed := toolOutcome(value, verb)
	if autoFailed && status != "failed" {
		status = "failed"
	}
	if b.step == "" {
		b.openStep(seq, at)
	}
	node := b.addChild(seq, at, "tool", status, "", flowToolDetail(nil, value))
	if node != nil {
		if verb != "" {
			node.Verb = verb
		}
		if title != "" {
			setTitle(node, title)
		}
		node.Outcome = outcome
		if status == "ok" || status == "failed" {
			node.End = flowTime(at)
		}
		if value.ToolCallID != "" {
			b.tools[value.ToolCallID] = node.ID
		}
		b.stepHasAction = true
	}
	if node != nil {
		b.activity = node.Title
	} else {
		b.activity = title
	}
	b.refreshStep(seq)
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
	toolID := ""
	group := ""
	toolTitle := ""
	if value.ToolCall.ToolCallID != "" {
		if id, ok := b.tools[value.ToolCall.ToolCallID]; ok {
			toolID = id
			if node := b.nodes[id]; node != nil {
				group = node.Group
				toolTitle = node.Title
			}
		}
	}
	if toolTitle == "" {
		_, toolTitle = describeTool(value.ToolCall)
	}
	if group == "" {
		if b.step == "" {
			b.openStep(seq, at)
		}
		group = b.step
	}
	title := "Asked permission"
	if toolTitle != "" {
		title = "Asked permission to " + lowerFirst(toolTitle)
	}
	detail := flowFieldValue("Kind", value.ToolCall.Kind, false)
	names := make([]string, 0, len(value.Options))
	for _, option := range value.Options {
		names = append(names, option.Name)
	}
	detail = setFlowField(detail, "Options", strings.Join(names, "\n"), false)
	node := b.addChildTo(group, seq, at, "permission", "waiting", "", detail)
	if node == nil {
		return
	}
	node.Verb = "permission"
	setTitle(node, title)
	node.Outcome = "waiting"
	if value.RequestID != "" {
		b.perms[value.RequestID] = node.ID
		b.permOptions[value.RequestID] = value.Options
	}
	if toolID != "" {
		b.permTool[node.ID] = toolID
	}
	b.refreshStepID(group, seq)
	b.activity = "Waiting for permission"
}

func permissionOutcome(value permissionResolvedData, options []permissionOptionData) string {
	if value.Cancelled {
		return "cancelled"
	}
	optionName := ""
	optionKind := ""
	for _, option := range options {
		if option.OptionID != value.OptionID {
			continue
		}
		optionName = option.Name
		optionKind = option.Kind
		break
	}
	kind := strings.ToLower(strings.TrimSpace(value.Kind))
	if kind == "" {
		kind = strings.ToLower(strings.TrimSpace(optionKind))
	}
	if kind == "" {
		kind = strings.ToLower(strings.TrimSpace(value.OptionID))
	}
	lowerName := strings.ToLower(strings.TrimSpace(optionName))
	if value.OptionID == "" {
		return "rejected"
	}
	if strings.HasPrefix(kind, "reject") || strings.HasPrefix(lowerName, "reject") || strings.HasPrefix(lowerName, "deny") {
		return "rejected"
	}
	return "allowed"
}

func permissionOptionName(value permissionResolvedData, options []permissionOptionData) string {
	for _, option := range options {
		if option.OptionID == value.OptionID {
			return strings.TrimSpace(option.Name)
		}
	}
	return strings.TrimSpace(value.OptionID)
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
	options := b.permOptions[value.RequestID]
	delete(b.permOptions, value.RequestID)
	node := b.nodes[id]
	if node == nil {
		return
	}
	outcome := permissionOutcome(value, options)
	status := "ok"
	if outcome == "rejected" || outcome == "cancelled" {
		status = "rejected"
	}
	node.Status = status
	node.Outcome = outcome
	node.End = flowTime(at)
	node.Seq = seq
	node.Detail = setFlowField(node.Detail, "Result", outcome, false)
	if name := permissionOptionName(value, options); name != "" {
		node.Detail = setFlowField(node.Detail, "Option", name, false)
	}
	if toolID, ok := b.permTool[id]; ok {
		delete(b.permTool, id)
		if tool := b.nodes[toolID]; tool != nil {
			name := permissionOptionName(value, options)
			permission := outcome
			if name != "" {
				permission += " (" + name + ")"
			}
			tool.Detail = setFlowField(tool.Detail, "Permission", permission, false)
			tool.Seq = seq
			if tool.Group != "" {
				b.refreshStepID(tool.Group, seq)
			}
		}
	}
	if node.Group != "" {
		b.refreshStepID(node.Group, seq)
	}
	b.activity = "Permission " + outcome
}

func (b *flowBuilder) startTurn(seq uint64, at time.Time, value turnStartData) {
	if b == nil {
		return
	}
	if b.curStage != "" {
		if node := b.nodes[b.curStage]; node != nil {
			if flowDetailValue(node.Detail, "Model") == "" {
				node.Detail = setFlowField(node.Detail, "Model", value.Model, false)
			}
			if flowDetailValue(node.Detail, "Mode") == "" {
				node.Detail = setFlowField(node.Detail, "Mode", value.Mode, false)
			}
			node.Seq = seq
		}
	}
	b.activity = "Turn started"
}

func (b *flowBuilder) endTurn(seq uint64, at time.Time, value turnEndData) {
	if b == nil {
		return
	}
	b.closeStep(seq, at)
	b.activity = "Turn ended"
	message := strings.TrimSpace(value.ErrorMessage)
	if message == "" {
		return
	}
	detail := flowFieldValue("Error", message, true)
	detail = setFlowField(detail, "Stop", value.StopReason, false)
	node := b.addStep(seq, at, "error", "", "failed", message, detail)
	if node == nil {
		return
	}
	node.Verb = "error"
	setTitle(node, "Turn failed: "+firstLine(message))
	node.End = flowTime(at)
	b.activity = "Turn failed"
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
	switch evType {
	case eventThoughtChunk, eventMessageChunk, eventToolCall, eventToolCallUpdate,
		eventPermissionRequest, eventPermissionResolved, eventUsage, eventUIStatus,
		eventModelUpdate, eventEffortUpdate, eventToolsUpdate, eventModeUpdate:
	default:
		b.closeStep(seq, at)
	}
	switch value := data.(type) {
	case stageUpdateData:
		b.enterStage(seq, at, value.Stage, value.Name)
	case sessionStartData:
		b.enterStage(seq, at, value.Stage, value.Name)
	case textChunkData:
		if evType == eventThoughtChunk {
			b.appendThought(seq, at, value.Content.Text)
		} else {
			b.appendMessage(seq, at, value.Content.Text)
		}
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
		title := "Asked the operator"
		if text := strings.TrimSpace(value.Title); text != "" {
			title += ": " + text
		}
		if node := b.addStep(seq, at, "ui", "", "waiting", value.Content, detail); node != nil {
			node.Verb = "ask"
			setTitle(node, title)
			node.Outcome = "waiting"
		}
		b.activity = "Waiting for input"
	case planData:
		lines := make([]string, 0, len(value.Entries))
		for _, entry := range value.Entries {
			lines = append(lines, "["+entry.Status+"] "+entry.Content)
		}
		detail := flowFieldValue("Steps", strings.Join(lines, "\n"), true)
		title := "Updated plan (" + strconv.Itoa(len(value.Entries)) + " steps)"
		if node := b.addStep(seq, at, "plan", "", "ok", strconv.Itoa(len(value.Entries))+" steps", detail); node != nil {
			node.Verb = "plan"
			setTitle(node, title)
			node.Outcome = strconv.Itoa(len(value.Entries)) + " steps"
			node.End = flowTime(at)
		}
		b.activity = "Plan updated"
	case checkStartedData:
		detail := flowFieldValue("Scope", value.Scope, false)
		detail = setFlowField(detail, "Checks", strings.Join(value.Checks, "\n"), true)
		if node := b.addStep(seq, at, "check", "", "running", value.Scope, detail); node != nil {
			node.Verb = "check"
			setTitle(node, "Running checks")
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
			node = b.addStep(seq, at, "check", "", status, summary, detail)
		} else {
			node.Status = status
			node.Seq = seq
			node.Summary = clipFlow(summary)
			node.Detail = detail
		}
		if node != nil {
			node.Verb = "check"
			setTitle(node, "Checks: "+summary)
			node.Outcome = summary
			node.End = flowTime(at)
		}
		b.activity = "Checks finished"
	case verdictData:
		status := verdictStatus(value.Verdict)
		detail := flowFieldValue("Reason", value.Reason, false)
		detail = setFlowField(detail, "Stage", value.Stage, false)
		title := "Verdict: " + value.Verdict
		if reason := firstSentence(value.Reason, maxToolTitle); reason != "" {
			title += " — " + reason
		}
		if node := b.addStep(seq, at, "verdict", "", status, value.Reason, detail); node != nil {
			node.Verb = "verdict"
			setTitle(node, title)
			node.Outcome = value.Verdict
			node.End = flowTime(at)
		}
		if b.curStage != "" {
			b.lastVerdict[b.curStage] = value.Verdict
		}
		b.activity = title
	case outputRejectedData:
		detail := flowFieldValue("Violations", strings.Join(value.Violations, "\n"), true)
		detail = setFlowField(detail, "Stage", value.Stage, false)
		title := "Output rejected (" + strconv.Itoa(len(value.Violations)) + " violations)"
		if node := b.addStep(seq, at, "output", "", "failed", strings.Join(value.Violations, "\n"), detail); node != nil {
			node.Verb = "output"
			setTitle(node, title)
			node.Outcome = strconv.Itoa(len(value.Violations)) + " violations"
			node.End = flowTime(at)
		}
		b.activity = "Output rejected"
	case outputAcceptedData:
		detail := flowFieldValue("Path", value.Path, true)
		detail = setFlowField(detail, "Outcome", value.Outcome, false)
		detail = setFlowField(detail, "Stage", value.Stage, false)
		title := "Output accepted"
		if strings.TrimSpace(value.Path) != "" {
			title += ": " + value.Path
		}
		if node := b.addStep(seq, at, "output", "", "ok", value.Path, detail); node != nil {
			node.Verb = "output"
			setTitle(node, title)
			node.Outcome = value.Outcome
			node.End = flowTime(at)
		}
		b.activity = "Output accepted"
	case evidenceReportData:
		detail := flowFieldValue("Reasons", strings.Join(value.Reasons, "\n"), false)
		detail = setFlowField(detail, "Unverified", strings.Join(value.Unverified, "\n"), true)
		detail = setFlowField(detail, "Stage", value.Stage, false)
		if node := b.addStep(seq, at, "evidence", "", "ok", strings.Join(value.Reasons, "\n"), detail); node != nil {
			node.Verb = "notice"
			setTitle(node, "Evidence report")
			node.End = flowTime(at)
		}
		b.activity = "Evidence report"
	case policyViolationData:
		detail := flowFieldValue("Reason", value.Reason, false)
		detail = setFlowField(detail, "Tool", flowToolLabel(value.ToolCall), false)
		title := "Policy violation"
		if reason := firstSentence(value.Reason, maxToolTitle); reason != "" {
			title += ": " + reason
		}
		if node := b.addStep(seq, at, "policy", "", "failed", value.Reason, detail); node != nil {
			node.Verb = "error"
			setTitle(node, title)
			node.End = flowTime(at)
		}
		b.activity = "Policy violation"
	case agentFallbackData:
		detail := flowFieldValue("Agent", value.Agent, false)
		detail = setFlowField(detail, "Reason", value.Reason, false)
		detail = setFlowField(detail, "Log", value.LogFile, true)
		if node := b.addStep(seq, at, "fallback", "", "info", value.Reason, detail); node != nil {
			node.Verb = "notice"
			setTitle(node, "Agent fallback: "+value.Agent)
			node.Outcome = value.Agent
		}
		b.activity = "Agent fallback"
	case errorData:
		detail := flowFieldValue("Message", value.Message, false)
		if node := b.addStep(seq, at, "error", "", "failed", value.Message, detail); node != nil {
			node.Verb = "error"
			setTitle(node, "Agent error: "+firstLine(value.Message))
			node.End = flowTime(at)
		}
		b.activity = "Agent error"
	case bridgeRejectData:
		if node := b.addStep(seq, at, "notice", "", "info", value.Reason, flowFieldValue("Reason", value.Reason, false)); node != nil {
			node.Verb = "notice"
			setTitle(node, "Bridge rejected")
		}
		b.activity = "Bridge rejected"
	case knowledgeIndexedData:
		detail := flowFieldValue("Chunks", strconv.Itoa(value.Chunks), false)
		detail = setFlowField(detail, "Entities", strconv.Itoa(value.Entities), false)
		if node := b.addStep(seq, at, "notice", "", "info", "", detail); node != nil {
			node.Verb = "notice"
			setTitle(node, "Knowledge indexed")
		}
		b.activity = "Knowledge indexed"
	case knowledgeFailedData:
		if node := b.addStep(seq, at, "notice", "", "failed", value.Error, flowFieldValue("Error", value.Error, true)); node != nil {
			node.Verb = "notice"
			setTitle(node, "Knowledge indexing failed")
		}
		b.activity = "Knowledge indexing failed"
	case widgetData:
		lines := strings.Join(value.Lines, "\n")
		if node := b.addStep(seq, at, "notice", "", "info", lines, flowFieldValue("Lines", lines, true)); node != nil {
			node.Verb = "notice"
			setTitle(node, "Widget: "+value.Key)
		}
		b.activity = "Widget " + value.Key
	case rawEventData:
		if node := b.addStep(seq, at, "notice", "", "info", value.Raw, flowFieldValue("Raw", value.Raw, true)); node != nil {
			node.Verb = "notice"
			setTitle(node, "Event: "+value.Type)
		}
		b.activity = "Event " + value.Type
	case notifyData:
		if path, ok := workflowCompletePath(value.Message); ok {
			if node := b.addStep(seq, at, "end", "", "ok", path, flowFieldValue("Path", path, true)); node != nil {
				node.Verb = "end"
				setTitle(node, "Workflow complete")
				node.Outcome = path
				node.End = flowTime(at)
			}
			b.activity = "Workflow complete"
			return
		}
		status := "info"
		if value.Level == "error" {
			status = "failed"
		}
		if node := b.addStep(seq, at, "notice", "", status, value.Message, flowFieldValue("Level", value.Level, false)); node != nil {
			node.Verb = "notice"
			setTitle(node, value.Message)
			node.Outcome = value.Level
		}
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
		case "tool", "check":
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
				if node.Outcome == "" || node.Outcome == "waiting" {
					node.Outcome = "cancelled"
				}
			}
		}
	}
	b.closeStep(stamp, at)
	for _, node := range b.nodes {
		if node == nil {
			continue
		}
		if node.Kind == "step" && node.Status == "running" {
			node.Status = status
			node.Seq = stamp
			node.End = flowTime(at)
		}
	}
	if b.curStage != "" {
		if node := b.nodes[b.curStage]; node != nil && node.Status == "running" {
			node.Status = status
			node.Seq = stamp
			node.End = flowTime(at)
		}
	}
	b.check = ""
	b.chunk = nil
	b.chunkKind = ""
	b.step = ""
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

func flowScripts() []string {
	return []string{"/static/flow.js"}
}

func flowStyles() []string {
	return []string{"/static/flow.css"}
}

func (s *Server) handleFlowList(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, views.FlowListPageView(s.flowListPage(r.Context())))
}

func (s *Server) flowListPage(ctx context.Context) views.FlowListPage {
	page := views.FlowListPage{
		Page:   s.page(ctx, "Endmin // Flows", "flows"),
		Banner: historyBanner,
	}
	for _, rec := range s.store.list() {
		st := rec.status()
		page.Runs = append(page.Runs, views.RunSummary{
			ID:        rec.runID,
			Task:      rec.taskText(),
			Model:     st.ModelLabel(),
			Tokens:    st.TotalTokensLabel(),
			State:     st.State(),
			Started:   st.Started.Format("2006-01-02 15:04:05"),
			StartedAt: st.Started,
			EndedAt:   st.StopAt(),
			Duration:  st.DurationLabel(),
		})
	}
	return page
}

func (s *Server) handleFlowPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, ok := s.store.get(id)
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Run not found")
		return
	}
	st := rec.status()
	page := s.page(r.Context(), "Endmin // Flow "+id, "flows")
	page.Scripts = flowScripts()
	page.Styles = flowStyles()
	s.render(w, r, http.StatusOK, views.FlowPageView(views.FlowPage{
		Page:         page,
		RunID:        rec.runID,
		Task:         rec.taskText(),
		Model:        st.ModelLabel(),
		State:        st.State(),
		Duration:     st.DurationLabel(),
		Live:         !rec.isEnded(),
		StartedAt:    st.Started,
		EndedAt:      st.StopAt(),
		SnapshotURL:  "/runs/" + url.PathEscape(rec.runID) + "/flow",
		StreamURL:    "/runs/" + url.PathEscape(rec.runID) + "/flow/stream",
		TraceURL:     "/history/" + url.PathEscape(rec.runID),
		WorkspaceURL: "/workspace/" + url.PathEscape(rec.runID),
	}))
}

func (s *Server) handleFlowJSON(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.store.get(r.PathValue("id"))
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Run not found")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	if err := json.NewEncoder(w).Encode(rec.flowSnapshot(flowQuerySeq(r))); err != nil {
		s.log.Warn("flow json encode failed", "error", err)
	}
}

func (s *Server) handleFlowStream(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.store.get(r.PathValue("id"))
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Run not found")
		return
	}
	controller := http.NewResponseController(w)
	headers := w.Header()
	headers.Set("Content-Type", "text/event-stream")
	headers.Set("Cache-Control", "no-cache")
	headers.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if err := controller.Flush(); err != nil {
		s.log.Warn("flow stream flush failed", "error", err)
		return
	}

	last := flowCursor(r)
	lastActivity := ""
	waiter, unregister := rec.wait()
	defer unregister()
	timer := time.NewTimer(sseHeartbeat)
	defer timer.Stop()

	for {
		delta := rec.flowSnapshot(last)
		if len(delta.Nodes)+len(delta.Edges) > 0 || delta.Activity != lastActivity {
			payload, err := json.Marshal(delta)
			if err != nil {
				s.log.Error("encode flow delta failed", "error", err)
				return
			}
			if err := writeSSE(w, controller, "flow", strconv.FormatUint(delta.Seq, 10), string(payload)); err != nil {
				return
			}
			lastActivity = delta.Activity
		}
		last = delta.Seq
		if delta.Ended {
			if err := writeSSE(w, controller, "end", strconv.FormatUint(delta.Seq, 10), "ended"); err != nil {
				s.log.Debug("flow stream end write failed", "error", err)
			}
			return
		}
		select {
		case <-waiter:
		case <-timer.C:
			if err := writeHeartbeat(w, controller); err != nil {
				return
			}
			timer.Reset(sseHeartbeat)
			continue
		case <-r.Context().Done():
			return
		case <-s.done:
			return
		}
		coalesce := time.NewTimer(sseCoalesce)
		select {
		case <-coalesce.C:
		case <-r.Context().Done():
			coalesce.Stop()
			return
		case <-s.done:
			coalesce.Stop()
			return
		}
	}
}

func flowCursor(r *http.Request) uint64 {
	if value := strings.TrimSpace(r.Header.Get("Last-Event-ID")); value != "" {
		if seq, err := strconv.ParseUint(value, 10, 64); err == nil {
			return seq
		}
	}
	return flowQuerySeq(r)
}

func flowQuerySeq(r *http.Request) uint64 {
	seq, err := strconv.ParseUint(strings.TrimSpace(r.URL.Query().Get("seq")), 10, 64)
	if err != nil {
		return 0
	}
	return seq
}

const (
	diffContext = "ctx"
	diffAdd     = "add"
	diffDel     = "del"

	diffCellCap = 4000
)

type diffLine = views.DiffLine

func diffLines(oldText *string, newText string) []diffLine {
	if oldText == nil {
		return addedLines(newText)
	}
	oldLines := splitLines(*oldText)
	newLines := splitLines(newText)
	if len(oldLines) > diffCellCap || len(newLines) > diffCellCap {
		return appendedLines(oldLines, newLines)
	}
	return lcsDiff(oldLines, newLines)
}

func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	trimmed := strings.TrimSuffix(text, "\n")
	if trimmed == "" {
		return []string{""}
	}
	return strings.Split(trimmed, "\n")
}

func addedLines(text string) []diffLine {
	lines := splitLines(text)
	out := make([]diffLine, 0, len(lines))
	for i, line := range lines {
		out = append(out, diffLine{Op: diffAdd, New: i + 1, Text: line})
	}
	return out
}

func appendedLines(oldLines, newLines []string) []diffLine {
	out := make([]diffLine, 0, len(oldLines)+len(newLines))
	for i, line := range oldLines {
		out = append(out, diffLine{Op: diffDel, Old: i + 1, Text: line})
	}
	for i, line := range newLines {
		out = append(out, diffLine{Op: diffAdd, New: i + 1, Text: line})
	}
	return out
}

func lcsDiff(oldLines, newLines []string) []diffLine {
	n, m := len(oldLines), len(newLines)
	table := make([][]int, n+1)
	for i := range table {
		table[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if oldLines[i] == newLines[j] {
				table[i][j] = table[i+1][j+1] + 1
				continue
			}
			table[i][j] = max(table[i+1][j], table[i][j+1])
		}
	}
	out := make([]diffLine, 0, n+m)
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case oldLines[i] == newLines[j]:
			out = append(out, diffLine{Op: diffContext, Old: i + 1, New: j + 1, Text: oldLines[i]})
			i++
			j++
		case table[i+1][j] >= table[i][j+1]:
			out = append(out, diffLine{Op: diffDel, Old: i + 1, Text: oldLines[i]})
			i++
		default:
			out = append(out, diffLine{Op: diffAdd, New: j + 1, Text: newLines[j]})
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, diffLine{Op: diffDel, Old: i + 1, Text: oldLines[i]})
	}
	for ; j < m; j++ {
		out = append(out, diffLine{Op: diffAdd, New: j + 1, Text: newLines[j]})
	}
	return out
}
