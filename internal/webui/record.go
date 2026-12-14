package webui

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

const maxRecordEvents = 10000

type record struct {
	run   *core.Run
	runID string
	task  core.Task
	src   <-chan core.Event

	mu              sync.Mutex
	driver          string
	started         time.Time
	ended           bool
	endedAt         time.Time
	failed          bool
	seq             uint64
	items           []*item
	events          []core.Event
	truncated       int
	assistantItem   *item
	thoughtItem     *item
	tools           map[string]*item
	toolNames       []string
	permissions     map[string]*item
	uiRequests      map[string]*item
	stage           int
	stageName       string
	mode            string
	model           string
	effort          string
	usage           usageTotals
	statuses        map[string]string
	toolCalls       int
	failedToolCalls int
	errors          int
	checksPassed    int
	checksTotal     int
	checksKnown     bool
	policyCount     int
	panesStamp      uint64
	lastEventAt     time.Time
	panesCache      views.Panes
	visitedStages   map[int]bool
	stageSeen       bool
	artifacts       []views.Artifact
	diffAdded       int
	diffRemoved     int
	ids             map[itemKind]int
	waiters         map[chan struct{}]struct{}
	flow            *flowBuilder
	queue           core.Queue
	restored        core.Queue
	restoredSeq     uint64
}

func newRecord(events <-chan core.Event, run *core.Run, runID string, task core.Task, started time.Time) *record {
	driver := ""
	if run != nil {
		driver = run.State().Driver
	}
	return &record{
		run:           run,
		runID:         runID,
		task:          task,
		src:           events,
		driver:        driver,
		started:       started,
		tools:         map[string]*item{},
		permissions:   map[string]*item{},
		uiRequests:    map[string]*item{},
		statuses:      map[string]string{},
		visitedStages: map[int]bool{},
		ids:           map[itemKind]int{},
		waiters:       map[chan struct{}]struct{}{},
		flow:          newFlowBuilder(runID, task.Text, started),
	}
}

func (r *record) consume() {
	if r.src == nil {
		r.finish()
		return
	}
	for ev := range r.src {
		r.apply(ev)
	}
	r.finish()
}

func (r *record) finish() {
	r.mu.Lock()
	r.seq++
	r.ended = true
	r.endedAt = time.Now()
	r.failed = r.run != nil && r.run.State().Status == core.StatusFailed
	r.flow.finish(r.seq, r.failed)
	r.resetChunks()
	for _, it := range r.permissions {
		if it.Permission == nil {
			continue
		}
		r.seq++
		it.Permission.Resolved = true
		it.Permission.Cancelled = true
		it.Permission.Expired = true
		it.Updated = r.seq
	}
	for _, it := range r.uiRequests {
		if it.UI == nil {
			continue
		}
		r.seq++
		it.UI.Resolved = true
		it.UI.Cancelled = true
		it.UI.Expired = true
		it.Updated = r.seq
	}
	r.permissions = map[string]*item{}
	r.uiRequests = map[string]*item{}
	r.notifyLocked()
	r.mu.Unlock()
}

func (r *record) apply(ev core.Event) {
	data := decodeEvent(ev)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	if len(r.events) < maxRecordEvents {
		r.events = append(r.events, ev)
	} else {
		r.truncated++
	}
	if ev.Type != eventMessageChunk && ev.Type != eventThoughtChunk {
		r.resetChunks()
	}
	at := ev.Time
	if at.IsZero() {
		at = time.Now()
	}
	if at.After(r.lastEventAt) {
		r.lastEventAt = at
	}
	r.flow.apply(r.seq, at, ev.Type, data)
	switch value := data.(type) {
	case turnStartData:
		r.mode = value.Mode
		if value.Model != "" {
			r.model = value.Model
		}
	case turnEndData:
		if value.ErrorMessage != "" {
			r.addNoticeLocked(at, "error", "Turn ended with an error", value.ErrorMessage)
		}
	case queueData:
		if ev.Type == eventQueueRestored {
			r.restored = normalizeQueue(value)
			r.restoredSeq = r.seq
			break
		}
		r.queue = normalizeQueue(value)
	case userMessageData:
		r.addUserLocked(at, value.Text, value.Kind)
	case textChunkData:
		if ev.Type == eventThoughtChunk {
			r.appendChunk(kindThought, at, ev.SessionID, value.Content.Text)
		} else {
			r.appendChunk(kindAssistant, at, ev.SessionID, value.Content.Text)
		}
	case toolCallData:
		r.applyToolLocked(at, value)
	case permissionPromptData:
		r.applyPermissionLocked(at, value)
	case permissionResolvedData:
		r.applyPermissionResolvedLocked(at, value)
	case uiRequestData:
		r.applyUIRequestLocked(at, value)
	case errorData:
		r.errors++
		r.addNoticeLocked(at, "error", "Agent error", value.Message)
	case usageData:
		r.applyUsageLocked(value)
	case planData:
		r.applyPlanLocked(at, value)
	case modeUpdateData:
		r.mode = value.ModeID
	case stageUpdateData:
		r.applyStageLocked(value.Stage, value.Name)
		r.addNoticeLocked(at, "stage", stageNoticeTitle(value.Stage, value.Name), "")
	case sessionStartData:
		r.applyStageLocked(value.Stage, value.Name)
		r.addNoticeLocked(at, "session", sessionStartTitle(value), "")
	case sessionUpdateData:
		r.applySessionUpdateLocked(at, value)
	case modelUpdateData:
		r.model = value.Model
	case effortUpdateData:
		r.effort = value.Effort
	case toolsUpdateData:
		r.toolNames = append([]string(nil), value.Tools...)
	case policyViolationData:
		r.policyCount++
		r.addNoticeLocked(at, "warning", "Policy violation", value.Reason)
	case agentFallbackData:
		r.addNoticeLocked(at, "warning", "Agent fallback: "+value.Agent, value.Reason)
	case bridgeRejectData:
		r.addNoticeLocked(at, "warning", "Bridge rejected", value.Reason)
	case notifyData:
		if path, ok := workflowCompletePath(value.Message); ok {
			r.addCompletionLocked(at, path)
			break
		}
		r.addNoticeLocked(at, value.Level, "Notice", value.Message)
	case statusData:
		r.statuses[value.Key] = value.Text
	case widgetData:
		r.addNoticeLocked(at, "notice", "Widget: "+value.Key, strings.Join(value.Lines, "\n"))
	case checkStartedData:
		r.applyCheckStartedLocked(at, value)
	case checkFinishedData:
		r.applyCheckFinishedLocked(at, value)
	case verdictData:
		r.addNoticeLocked(at, "verdict", "Verdict: "+value.Verdict, verdictText(value))
	case outputRejectedData:
		r.addNoticeLocked(at, "warning", "Output rejected", strings.Join(value.Violations, "\n"))
	case outputAcceptedData:
		r.addArtifactLocked(value.Path)
		r.addNoticeLocked(at, "notice", "Output accepted", value.Path)
	case evidenceReportData:
		r.addNoticeLocked(at, "notice", "Evidence report", strings.Join(value.Reasons, "\n"))
	case knowledgeIndexedData:
		r.addNoticeLocked(at, "notice", "Knowledge indexed", strconv.Itoa(value.Chunks)+" chunks, "+strconv.Itoa(value.Entities)+" entities")
	case knowledgeFailedData:
		r.addNoticeLocked(at, "warning", "Knowledge indexing failed", value.Error)
	case rawEventData:
		r.addNoticeLocked(at, "notice", "Event: "+ev.Type, value.Raw)
	}
	r.notifyLocked()
}

func (r *record) applyStageLocked(stage int, name string) {
	r.stage = stage
	r.stageSeen = true
	if strings.TrimSpace(name) != "" {
		r.stageName = name
	}
	if r.visitedStages == nil {
		r.visitedStages = map[int]bool{}
	}
	r.visitedStages[stage] = true
}

func workflowCompletePath(message string) (string, bool) {
	const prefix = "Workflow complete: "
	trimmed := strings.TrimSpace(message)
	if !strings.HasPrefix(trimmed, prefix) {
		return "", false
	}
	path := strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
	if path == "" {
		return "", false
	}
	return path, true
}

func (r *record) addArtifactLocked(path string) {
	path = strings.TrimSpace(path)
	if path == "" {
		return
	}
	for _, artifact := range r.artifacts {
		if artifact.Path == path {
			return
		}
	}
	r.artifacts = append(r.artifacts, views.Artifact{Label: views.ArtifactLabel(path), Path: path, Href: views.ArtifactHref(path)})
}

func (r *record) addCompletionLocked(at time.Time, path string) {
	it := r.newItem(kindCompletion, "")
	it.Time = at
	it.Level = "success"
	it.Text = "Workflow complete"
	it.Meta = strings.TrimSpace(path)
	it.Updated = r.seq
	r.addArtifactLocked(path)
}

func verdictText(value verdictData) string {
	parts := make([]string, 0, 2)
	if value.Stage != "" {
		parts = append(parts, "stage "+value.Stage)
	}
	if value.Reason != "" {
		parts = append(parts, value.Reason)
	}
	return strings.Join(parts, ": ")
}

func sessionStartTitle(value sessionStartData) string {
	name := strings.TrimSpace(value.Name)
	if name == "" && value.Stage >= 0 && value.Stage < len(workflow.StageNames) {
		name = workflow.StageNames[value.Stage]
	}
	if name == "" {
		name = "stage " + strconv.Itoa(value.Stage)
	}
	title := "Session started · " + name
	if value.Live {
		title += " (live)"
	}
	return title
}

func (r *record) applySessionUpdateLocked(at time.Time, value sessionUpdateData) {
	switch value.Kind {
	case "config_option_update":
		var data sessionConfigUpdateData
		if err := json.Unmarshal(value.Update, &data); err != nil {
			return
		}
		lines := make([]string, 0, len(data.ConfigOptions))
		for _, option := range data.ConfigOptions {
			if option.CurrentValue == "" {
				continue
			}
			var previous *string
			switch option.ID {
			case "model":
				previous = &r.model
			case "thought_level":
				previous = &r.effort
			case "mode":
				previous = &r.mode
			default:
				continue
			}
			if *previous == option.CurrentValue {
				continue
			}
			*previous = option.CurrentValue
			lines = append(lines, option.ID+" = "+option.CurrentValue)
		}
		if len(lines) == 0 {
			return
		}
		r.addNoticeLocked(at, "session", "Session config", strings.Join(lines, "\n"))
	case "session_info_update":
		var data sessionInfoData
		if err := json.Unmarshal(value.Update, &data); err != nil {
			return
		}
		if strings.TrimSpace(data.Title) == "" {
			return
		}
		r.addNoticeLocked(at, "session", "Session info", data.Title)
	}
}

func (r *record) applyUsageLocked(value usageData) {
	if value.Used > 0 {
		r.usage.Used = value.Used
	}
	if value.Size > 0 {
		r.usage.Size = value.Size
	}
	if value.Meta != nil {
		r.usage.Prompt += value.Meta.PromptTokens
		r.usage.Completion += value.Meta.CompletionTokens
	}
}

func (r *record) applyPlanLocked(at time.Time, value planData) {
	if len(value.Entries) == 0 {
		return
	}
	lines := make([]string, 0, len(value.Entries))
	plan := make([]views.PlanEntry, 0, len(value.Entries))
	for _, entry := range value.Entries {
		line := "[" + entry.Status + "] " + entry.Content
		if entry.Priority != "" {
			line += " (" + entry.Priority + ")"
		}
		lines = append(lines, line)
		plan = append(plan, views.PlanEntry{Status: entry.Status, Content: entry.Content, Priority: entry.Priority})
	}
	it := r.newItem(kindNotice, "")
	it.Time = at
	it.Level = "plan"
	it.Text = "Execution plan"
	it.Lines = lines
	it.Plan = plan
	it.Updated = r.seq
}

func (r *record) applyToolLocked(at time.Time, value toolCallData) {
	id := ""
	if value.ToolCallID != "" {
		id = "tool-" + safeID(value.ToolCallID)
	}
	it := r.tools[value.ToolCallID]
	if it == nil {
		it = r.newItem(kindTool, id)
		it.RawID = value.ToolCallID
		it.Tool = &toolView{ID: value.ToolCallID}
		r.toolCalls++
		if value.ToolCallID != "" {
			r.tools[value.ToolCallID] = it
		}
	}
	tool := it.Tool
	if value.Title != "" {
		tool.Title = value.Title
	}
	if value.Name != "" {
		tool.Name = value.Name
	}
	if value.Kind != "" {
		tool.Kind = value.Kind
	}
	if value.Status != "" {
		wasFailed := tool.Status == "failed"
		tool.Status = value.Status
		if !wasFailed && tool.Status == "failed" {
			r.failedToolCalls++
		} else if wasFailed && tool.Status != "failed" && r.failedToolCalls > 0 {
			r.failedToolCalls--
		}
	}
	if len(value.Locations) > 0 {
		locations := make([]string, 0, len(value.Locations))
		for _, location := range value.Locations {
			if location.Path == "" {
				continue
			}
			if location.Line != nil {
				locations = append(locations, location.Path+":"+strconv.Itoa(*location.Line))
				continue
			}
			locations = append(locations, location.Path)
		}
		tool.Locations = locations
	}
	if value.RawInput != nil {
		if command := toolCommand(value.RawInput); command != "" {
			tool.Command = command
		}
		if input := toolInput(value.RawInput); input != "" {
			tool.Input = input
		}
	}
	if value.RawOutput != nil {
		if output := toolOutput(value.RawOutput); output != "" {
			tool.Output = output
		}
	}
	var diffs []fileDiff
	var chunks []string
	for _, content := range value.Content {
		switch content.Type {
		case "diff":
			path := content.Path
			if path == "" {
				path = tool.Title
			}
			diffs = append(diffs, fileDiff{Path: path, Added: content.OldText == nil, Lines: diffLines(content.OldText, content.NewText)})
		case "content":
			if content.Content != nil && content.Content.Text != "" {
				chunks = append(chunks, content.Content.Text)
			}
		}
	}
	if len(diffs) > 0 {
		oldAdded, oldRemoved := diffTotals(tool.Diffs)
		newAdded, newRemoved := diffTotals(diffs)
		r.diffAdded += newAdded - oldAdded
		r.diffRemoved += newRemoved - oldRemoved
		tool.Diffs = diffs
	}
	if len(chunks) > 0 {
		tool.Output = strings.Join(chunks, "\n")
	}
	if value.Status == "failed" && tool.Output != "" {
		tool.Summary = tool.Output
	}
	it.Time = at
	it.Updated = r.seq
}

func diffTotals(diffs []fileDiff) (int, int) {
	added, removed := 0, 0
	for _, diff := range diffs {
		for _, line := range diff.Lines {
			switch line.Op {
			case diffAdd:
				added++
			case diffDel:
				removed++
			}
		}
	}
	return added, removed
}

func toolCommand(raw json.RawMessage) string {
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ""
	}
	for _, key := range []string{"command", "cmd", "script"} {
		if text, ok := payload[key].(string); ok && strings.TrimSpace(text) != "" {
			return text
		}
	}
	return ""
}

const maxToolInput = 16 * 1024

func toolInput(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, raw, "", "  "); err != nil {
		return clipToolInput(string(raw))
	}
	return clipToolInput(pretty.String())
}

func clipToolInput(text string) string {
	if len(text) <= maxToolInput {
		return text
	}
	cut := maxToolInput
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "\n… (truncated)"
}

func toolOutput(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return string(raw)
	}
	parts := make([]string, 0, 3)
	for _, key := range []string{"output", "stdout", "stderr", "text", "content"} {
		if text, ok := payload[key].(string); ok && text != "" {
			parts = append(parts, text)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	pretty, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return string(raw)
	}
	return string(pretty)
}

func (r *record) applyPermissionLocked(at time.Time, value permissionPromptData) {
	it := r.permissions[value.RequestID]
	if it == nil {
		it = r.newItem(kindPermission, "permission-"+safeID(value.RequestID))
		it.RawID = value.RequestID
		perm := &permissionView{ItemID: it.ID, RequestID: value.RequestID}
		for _, option := range value.Options {
			perm.Options = append(perm.Options, permissionOptionView{ID: option.OptionID, Name: option.Name, Kind: option.Kind})
		}
		it.Permission = perm
		if value.RequestID != "" {
			r.permissions[value.RequestID] = it
		}
	}
	if value.ToolCall.Title != "" {
		it.Permission.Title = value.ToolCall.Title
	}
	if value.ToolCall.Kind != "" {
		it.Permission.Tool = value.ToolCall.Kind
	}
	it.Time = at
	it.Updated = r.seq
}

func (r *record) applyPermissionResolvedLocked(at time.Time, value permissionResolvedData) {
	it := r.permissions[value.RequestID]
	if it == nil {
		it = r.findPermissionLocked(value.RequestID)
	}
	if it == nil {
		it = r.newItem(kindPermission, "permission-"+safeID(value.RequestID))
		it.RawID = value.RequestID
		it.Permission = &permissionView{ItemID: it.ID, RequestID: value.RequestID}
	}
	delete(r.permissions, value.RequestID)
	it.Permission.Resolve(value.OptionID, value.Cancelled)
	it.Time = at
	it.Updated = r.seq
}

func (r *record) applyUIRequestLocked(at time.Time, value uiRequestData) {
	it := r.newItem(kindUIRequest, "ui-"+safeID(value.RequestID))
	it.RawID = value.RequestID
	it.UI = &uiRequestView{
		ItemID:    it.ID,
		RequestID: value.RequestID,
		Kind:      value.Kind,
		Title:     value.Title,
		Content:   value.Content,
		Options:   append([]string(nil), value.Options...),
	}
	it.Time = at
	it.Updated = r.seq
	if value.RequestID != "" {
		r.uiRequests[value.RequestID] = it
	}
}

func (r *record) applyCheckStartedLocked(at time.Time, value checkStartedData) {
	it := r.newItem(kindCheck, "")
	it.Check = &checkView{
		Stage:  value.Stage,
		Scope:  value.Scope,
		Checks: append([]string(nil), value.Checks...),
	}
	it.Time = at
	it.Updated = r.seq
}

func (r *record) applyCheckFinishedLocked(at time.Time, value checkFinishedData) {
	for _, it := range slices.Backward(r.items) {

		if it.Kind != kindCheck || it.Check == nil || it.Check.Finished {
			continue
		}
		it.Check.Finished = true
		it.Check.Passed = value.Passed
		it.Check.Failed = value.Failed
		it.Check.New = value.New
		it.Check.Unknown = value.Unknown
		it.Check.Fixed = value.Fixed
		it.Check.Flaky = value.Flaky
		it.Meta = value.ID
		it.Time = at
		it.Updated = r.seq
		r.recountChecksLocked()
		return
	}
}

func (r *record) recountChecksLocked() {
	r.checksPassed = 0
	r.checksTotal = 0
	r.checksKnown = false
	for _, it := range r.items {
		if it.Check == nil || !it.Check.Finished {
			continue
		}
		r.checksKnown = true
		r.checksPassed += it.Check.Passed
		r.checksTotal += it.Check.Passed + it.Check.Failed
	}
}

func (r *record) addNoticeLocked(at time.Time, level, title, text string) {
	it := r.newItem(kindNotice, "")
	it.Time = at
	it.Level = level
	it.Text = title
	if strings.TrimSpace(text) != "" {
		it.Lines = []string{text}
	}
	it.Updated = r.seq
}

func (r *record) addRunNotice(level, title, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	r.addNoticeLocked(time.Now(), level, title, text)
	r.notifyLocked()
}

func normalizeQueue(q core.Queue) core.Queue {
	return core.Queue{
		Steering: append([]string{}, q.Steering...),
		FollowUp: append([]string{}, q.FollowUp...),
	}
}

func (r *record) addUser(text, mode string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	r.addUserLocked(time.Now(), text, mode)
	r.notifyLocked()
}

func (r *record) addUserLocked(at time.Time, text, mode string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	r.resetChunks()
	it := r.newItem(kindUser, "")
	it.Mode = mode
	it.Text = text
	it.Time = at
	it.Updated = r.seq
}

func (r *record) resolvePermission(reqID, option string) (itemView, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	it := r.permissions[reqID]
	if it == nil {
		it = r.findPermissionLocked(reqID)
	}
	if it == nil || it.Permission == nil {
		return itemView{}, false
	}
	it.Permission.Resolve(option, option == "")
	delete(r.permissions, reqID)
	r.seq++
	it.Updated = r.seq
	r.notifyLocked()
	return it.view(), true
}

func (r *record) resolveUI(reqID, value string, ok bool) (itemView, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	it := r.uiRequests[reqID]
	if it == nil || it.UI == nil {
		return itemView{}, false
	}
	it.UI.Resolved = true
	it.UI.Cancelled = !ok
	it.UI.Value = value
	it.UI.Expired = false
	delete(r.uiRequests, reqID)
	r.seq++
	it.Updated = r.seq
	r.notifyLocked()
	return it.view(), true
}

func (r *record) findPermissionLocked(reqID string) *item {
	for _, it := range slices.Backward(r.items) {

		if it.Kind == kindPermission && it.Permission != nil && it.Permission.RequestID == reqID {
			return it
		}
	}
	return nil
}

func (r *record) toolView(toolID string) (itemView, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	it := r.tools[toolID]
	if it == nil {
		return itemView{}, false
	}
	return it.view(), true
}

func (r *record) status() statusView {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.statusLocked()
}

func (r *record) taskText() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.task.Text
}

func (r *record) link(active string) views.RunLink {
	r.mu.Lock()
	defer r.mu.Unlock()
	status := r.statusLocked()
	link := views.RunLink{ID: r.runID, Task: r.task.Text, Status: status.State().Key, Active: r.runID == active, Started: r.started, Duration: status.DurationLabel(), Anchor: safeID(r.runID), Stopped: status.Stopped}
	if r.ended {
		link.Ended = r.endedAt
	}
	return link
}

func (r *record) snapshot(since uint64) ([]itemView, views.Chrome, bool, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	status := r.statusLocked()
	live := status.Live()
	items := make([]itemView, 0, len(r.items))
	for _, it := range r.items {
		if it.Updated > since {
			streaming := live && (it == r.assistantItem || it == r.thoughtItem)
			items = append(items, it.viewWith(streaming))
		}
	}
	panes, stamp := r.panesLocked()
	chrome := views.Chrome{
		RunID:      r.runID,
		Task:       r.task.Text,
		Status:     status,
		Panes:      panes,
		PanesStamp: stamp,
	}
	return items, chrome, r.ended, r.seq
}

func (r *record) flowSnapshot(since uint64) flowDelta {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.flow.delta(since, r.runID, r.seq, r.ended, r.failed)
}

func (r *record) restoredMark() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.restoredSeq
}

func (r *record) restoredSince(seq uint64) (core.Queue, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.restoredSeq <= seq {
		return core.Queue{}, seq
	}
	return r.restored, r.restoredSeq
}

func (r *record) statusLocked() statusView {
	status := statusView{
		RunID:            r.runID,
		Driver:           r.driver,
		Stage:            r.stage,
		StageName:        r.stageName,
		Mode:             r.mode,
		Model:            r.model,
		Effort:           r.effort,
		Pending:          len(r.permissions) + len(r.uiRequests),
		ToolCalls:        r.toolCalls,
		FailedToolCalls:  r.failedToolCalls,
		Errors:           r.errors,
		Usage:            r.usage,
		ChecksPassed:     r.checksPassed,
		ChecksTotal:      r.checksTotal,
		ChecksKnown:      r.checksKnown,
		Started:          r.started,
		Ended:            r.endedAt,
		EndedOK:          r.ended,
		Stages:           r.stagesLocked(),
		StagesVisited:    len(r.visitedStages),
		Artifacts:        append([]views.Artifact(nil), r.artifacts...),
		DiffAdded:        r.diffAdded,
		DiffRemoved:      r.diffRemoved,
		Terminals:        r.terminalsLocked(),
		PolicyViolations: r.policyCount,
		Queue:            r.queue,
	}
	if r.ended {
		status.Status = core.StatusClosed
		if r.failed {
			status.Status = core.StatusFailed
		}
		status.LastMessage = r.lastMessageLocked()
		status.Activity, status.ActivityKind = r.activityLocked(status.Status)
		return status
	}
	status.Status = core.StatusRunning
	if r.run != nil {
		state := r.run.State()
		status.Status = state.Status
		if state.Driver != "" {
			status.Driver = state.Driver
		}
		if state.Workflow.Stage != 0 {
			status.Stage = state.Workflow.Stage
		}
		if state.Workflow.StageName != "" {
			status.StageName = state.Workflow.StageName
		}
		status.Stages = stageMarks(status.Stage, r.stageSeen || state.Workflow.Stage > 0)
		if status.Mode == "" {
			status.Mode = state.Workflow.Mode
		}
		if status.Model == "" {
			status.Model = state.Workflow.Model
		}
		if status.Effort == "" {
			status.Effort = state.Workflow.Effort
		}
		status.SteeringMode = state.Workflow.SteeringMode
		status.FollowUpMode = state.Workflow.FollowUpMode
		if state.Status == core.StatusIdle || state.Status == core.StatusFailed {
			status.Closable = true
		}
	}
	if status.Status == core.StatusIdle || status.Status == core.StatusFailed {
		status.Stopped = r.stoppedAtLocked()
	}
	status.Activity, status.ActivityKind = r.activityLocked(status.Status)
	if status.Status == core.StatusFailed {
		status.Activity = "Failed after " + views.FormatDuration(status.Duration())
		status.ActivityKind = "failed"
	}
	return status
}

func (r *record) stoppedAtLocked() time.Time {
	if r.lastEventAt.IsZero() || r.lastEventAt.Before(r.started) {
		return r.started
	}
	return r.lastEventAt
}

func (r *record) activityLocked(status string) (string, string) {
	if r.ended {
		duration := views.FormatDuration(r.endedAt.Sub(r.started))
		if r.failed {
			return "Failed after " + duration, "failed"
		}
		return "Completed in " + duration, "completed"
	}
	if r.thoughtItem != nil {
		return "Thinking…", "thinking"
	}
	if r.assistantItem != nil {
		return "Responding…", "responding"
	}
	for _, it := range slices.Backward(r.items) {
		if it.Kind != kindTool || it.Tool == nil {
			continue
		}
		if it.Tool.Status == "pending" || it.Tool.Status == "in_progress" {
			return "Running " + toolTitle(it.Tool), "tool"
		}
	}
	for _, it := range slices.Backward(r.items) {
		if it.Check != nil && !it.Check.Finished {
			return "Running checks", "checks"
		}
	}
	if len(r.permissions)+len(r.uiRequests) > 0 {
		return "Waiting for you", "waiting"
	}
	if status == core.StatusIdle {
		return "Idle — send a follow-up", "idle"
	}
	return "Working…", "working"
}

func toolTitle(tool *toolView) string {
	if strings.TrimSpace(tool.Title) != "" {
		return tool.Title
	}
	if strings.TrimSpace(tool.Name) != "" {
		return tool.Name
	}
	return "tool"
}

func (r *record) stagesLocked() []views.StageMark {
	return stageMarks(r.stage, r.stageSeen)
}

func stageMarks(stage int, seen bool) []views.StageMark {
	marks := make([]views.StageMark, 0, len(workflow.Stages))
	for index, spec := range workflow.Stages {
		state := "pending"
		if seen {
			switch {
			case index < stage:
				state = "done"
			case index == stage:
				state = "current"
			}
		}
		marks = append(marks, views.StageMark{Label: spec.Label, State: state})
	}
	return marks
}

func (r *record) terminalsLocked() int {
	count := 0
	for _, it := range r.items {
		if it.Tool == nil {
			continue
		}
		if it.Tool.Kind == "execute" || it.Tool.Command != "" || it.Tool.Output != "" {
			count++
		}
	}
	return count
}

func (r *record) lastMessageLocked() string {
	for _, it := range slices.Backward(r.items) {
		if it.Kind != kindAssistant || strings.TrimSpace(it.Text) == "" {
			continue
		}
		return views.Truncate(strings.TrimSpace(it.Text), 300)
	}
	return ""
}

func (r *record) panes() (views.Panes, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.panesLocked()
}

func (r *record) panesStampLocked() uint64 {
	stamp := uint64(0)
	for _, it := range r.items {
		if it.Kind != kindTool && it.Kind != kindCheck {
			continue
		}
		if it.Updated > stamp {
			stamp = it.Updated
		}
	}
	return stamp
}

func (r *record) panesLocked() (views.Panes, uint64) {
	stamp := r.panesStampLocked()
	if stamp != 0 && stamp == r.panesStamp {
		return r.panesCache, stamp
	}
	panes := r.buildPanesLocked()
	r.panesStamp = stamp
	r.panesCache = panes
	return panes, stamp
}

func (r *record) buildPanesLocked() views.Panes {
	ws := views.Workspace{Items: make([]itemView, 0, len(r.items))}
	for _, it := range r.items {
		ws.Items = append(ws.Items, it.view())
	}
	return ws.Panes()
}

func stageNoticeTitle(stage int, name string) string {
	name = strings.TrimSpace(name)
	if name != "" {
		return "Stage · " + name
	}
	if stage > 0 {
		return "Stage " + strconv.Itoa(stage)
	}
	return "Stage update"
}

func (r *record) policyViolations() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.policyCount
}

func (r *record) latestTools() ([]string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.toolNames) == 0 {
		return nil, false
	}
	return append([]string(nil), r.toolNames...), true
}

func (r *record) traceEvents() ([]core.Event, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]core.Event(nil), r.events...), r.truncated
}

func (r *record) isEnded() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ended
}

func (r *record) wait() (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	r.mu.Lock()
	r.waiters[ch] = struct{}{}
	ended := r.ended
	r.mu.Unlock()
	if ended {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return ch, func() {
		r.mu.Lock()
		delete(r.waiters, ch)
		r.mu.Unlock()
	}
}

func (r *record) notifyLocked() {
	for ch := range r.waiters {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
