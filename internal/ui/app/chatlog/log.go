package chatlog

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/toolview"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

const (
	MaxLog   = 600
	MaxSteps = 60

	toolPeek   = 5
	diffPeek   = 24
	workerPeek = 12

	ClassTools    = "tools"
	ClassThinking = "thinking"
	ClassPlan     = "plan"
)

type BlockRow struct {
	Mark   string
	Label  string
	Value  string
	Good   bool
	Accent bool
}

type WorkerActivity struct {
	Worker  string `json:"worker"`
	Label   string `json:"label"`
	Model   string `json:"model"`
	Done    bool   `json:"done"`
	Summary string `json:"summary"`
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	Text    string `json:"text"`
	Failed  bool   `json:"failed"`
}

type Log struct {
	patch   func(view.Patch)
	seq     int
	ids     []string
	grows   string
	growing view.Kind

	model, primary string
	labelled       string

	tools   []*toolPart
	plan    planPart
	workers []*workerPart
	cwd     string
	home    string
	last    strings.Builder
}

type toolPart struct {
	id             string
	call           toolview.ToolCall
	started, ended time.Time
}

type planPart struct {
	id             string
	entries        []toolview.PlanEntry
	started, ended time.Time
}

func (t *toolPart) over() bool { return toolview.ToolTerminal(t.call.Status) }

type workerPart struct {
	id, worker, label string
	tools, seq        int
	steps             []string
	started, ended    time.Time
	failed            bool
	summary           string
	calls             []*toolPart
}

func New(patch func(view.Patch)) *Log { return &Log{patch: patch} }

func (l *Log) SetPaths(cwd, home string) { l.cwd, l.home = cwd, home }

func (l *Log) next() string {
	l.seq++
	return "n" + strconv.Itoa(l.seq)
}

func (l *Log) PushNode(node view.Node) string {
	if node.ID == "" {
		node.ID = l.next()
	}
	l.grows = ""
	l.ids = append(l.ids, node.ID)
	l.patch(view.Patch{Op: view.Add, Slot: view.Log, Nodes: []view.Node{node}})
	if len(l.ids) > MaxLog {
		l.patch(view.Patch{Op: view.Drop, ID: l.ids[0]})
		l.ids = slices.Delete(l.ids, 0, 1)
	}
	return node.ID
}

func (l *Log) said(node view.Node) {
	l.labelled = ""
	l.PushNode(node)
}

func (l *Log) speak(node view.Node) string {
	if l.model != l.labelled {
		l.labelled = l.model
		if !SameModel(l.model, l.primary) {
			l.PushNode(view.Node{Kind: view.Text, Text: "◆ " + ModelName(l.model), Tone: view.Dim, Class: view.Label})
		}
	}
	return l.PushNode(node)
}

func (l *Log) Clear() {
	*l = Log{patch: l.patch, seq: l.seq, model: l.model, primary: l.primary, cwd: l.cwd, home: l.home}
	l.patch(view.Patch{Op: view.Put, Slot: view.Log})
}

func (l *Log) SetModelContext(model, primary string) { l.model, l.primary = model, primary }

func (l *Log) SetModel(model string) { l.model = model }

func (l *Log) SetPrimary(primary string) { l.primary = primary }

func (l *Log) PushUser(text string) { l.said(view.Node{Kind: view.Message, Text: text}) }

func (l *Log) PushNotice(level, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	tone := view.Plain
	switch level {
	case "success":
		tone = view.Success
	case "warning":
		tone = view.Warning
	case "error":
		tone = view.Error
	}
	l.PushNode(view.Node{Kind: view.Notice, Text: text, Tone: tone})
}

func (l *Log) PushTable(title string, rows []BlockRow) {
	cells := make([][]view.Cell, len(rows))
	for i, row := range rows {
		mark, name := view.Cell{Text: row.Mark, Tone: view.Muted}, view.Cell{Text: row.Label}
		if row.Good {
			mark.Tone = view.Success
		}
		if row.Accent {
			name.Tone = view.Accent
		}
		cells[i] = []view.Cell{mark, name, {Text: row.Value, Tone: view.Dim}}
	}
	l.PushNode(view.Node{Kind: view.Table, Label: title, Rows: cells})
}

func (l *Log) PushBanner(name string) {
	if strings.TrimSpace(name) == "" {
		return
	}
	node := view.Node{Kind: view.Rule, Label: "Stage: " + name}
	if !SameModel(l.model, l.primary) {
		node.Detail = ModelName(l.model)
	}
	l.said(node)
}

func (l *Log) PushAssistant(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	l.resetLast(text)
	l.speak(view.Node{Kind: view.Markdown, Marker: "●", Text: text})
}

func (l *Log) AppendAssistant(text string) {
	if text == "" {
		return
	}
	if l.grows != "" && l.growing == view.Markdown {
		l.writeLast(text)
		l.patch(view.Patch{Op: view.Grow, ID: l.grows, Text: text})
		return
	}
	l.resetLast(text)
	l.grows, l.growing = l.speak(view.Node{Kind: view.Markdown, Marker: "●", Text: text}), view.Markdown
}

func (l *Log) AppendThinking(text string) {
	if text == "" {
		return
	}
	if l.grows != "" && l.growing == view.Block {
		l.patch(view.Patch{Op: view.Grow, ID: l.grows, Text: text})
		return
	}
	l.grows, l.growing = l.speak(thought("", text)), view.Block
}

func thought(id, text string) view.Node {
	return view.Node{ID: id, Kind: view.Block, Class: ClassThinking, Marker: "✻", Label: "Thinking…", Text: text, Tone: view.Muted, Fold: true}
}

func (l *Log) resetLast(text string) {
	l.last.Reset()
	l.writeLast(text)
}

func (l *Log) writeLast(text string) {
	if _, err := l.last.WriteString(text); err != nil {
		l.last.Reset()
	}
}

func (l *Log) LastAnswer() string { return l.last.String() }

func (l *Log) ApplyTool(call toolview.ToolCall, at time.Time) {
	part := findCall(l.tools, call)
	fresh := part == nil
	if fresh {
		part = &toolPart{started: eventTime(at)}
		if !toolview.ToolTerminal(call.Status) {
			l.tools = append(l.tools, part)
		}
	}
	part.merge(call, at)
	if fresh {
		part.id = l.speak(l.toolNode(part))
		return
	}
	l.patch(view.Patch{Op: view.Swap, ID: part.id, Nodes: []view.Node{l.toolNode(part)}})
	if part.over() {
		l.tools = slices.DeleteFunc(l.tools, func(t *toolPart) bool { return t == part })
	}
}

func findCall(parts []*toolPart, call toolview.ToolCall) *toolPart {
	for _, part := range slices.Backward(parts) {
		if call.ToolCallID != "" && part.call.ToolCallID == call.ToolCallID {
			return part
		}
	}
	for _, part := range slices.Backward(parts) {
		if !part.over() && (call.ToolCallID == "" || part.call.ToolCallID == "") {
			return part
		}
	}
	return nil
}

func (t *toolPart) merge(call toolview.ToolCall, at time.Time) {
	toolview.MergeTool(&t.call, call)
	if t.over() && t.ended.IsZero() {
		t.ended = eventTime(at)
	}
}

func (l *Log) toolNode(t *toolPart) view.Node {
	node := view.Node{
		ID: t.id, Kind: view.Block, Class: ClassTools, Fold: true, Folded: true, Peek: toolPeek,
		Label: toolview.ToolDisplayName(toolview.ToolTitle(t.call)), Detail: toolview.ToolArgsLine(t.call.RawInput),
		State: view.Running, Since: view.Millis(t.started),
	}
	failed := t.call.Status == acp.ToolStatusFailed
	if t.over() {
		node.State, node.Since = view.Done, 0
		if failed {
			node.State = view.Failed
		}
		if t.ended.After(t.started) {
			node.Took = t.ended.Sub(t.started).Milliseconds()
		}
	}
	content := strings.TrimRight(toolview.ToolBody(t.call), "\n")
	if content == "" {
		return node
	}
	if files, ok := toolview.ParseUnifiedDiff(content); ok && !failed {
		node.Peek = diffPeek
		for _, file := range files {
			path := l.displayPath(file.Path)
			diff := view.Node{Kind: view.Diff, Label: toolview.DiffSummary(file, path), Lang: file.Path, Lines: make([]view.Line, len(file.Lines))}
			for i, line := range file.Lines {
				diff.Lines[i] = view.Line{Op: string(line.Kind), Old: line.Old, New: line.New, Text: line.Text}
			}
			node.Children = append(node.Children, diff)
		}
		return node
	}
	body := view.Node{Kind: view.Code, Text: content, Tone: view.Muted}
	if failed {
		body.Tone = view.Error
	}
	node.Children = []view.Node{body}
	return node
}

func (l *Log) displayPath(path string) string {
	if l.cwd != "" {
		if rel, ok := strings.CutPrefix(path, strings.TrimSuffix(l.cwd, "/")+"/"); ok {
			return rel
		}
	}
	return ShortenHome(path, l.home)
}

func eventTime(at time.Time) time.Time {
	if at.IsZero() {
		return time.Now()
	}
	return at
}

// ApplyPlan shows the model's task list as one block that it keeps up to
// date: the task in hand turns, those done are struck off.
func (l *Log) ApplyPlan(entries []toolview.PlanEntry, at time.Time) {
	at = eventTime(at)
	if l.plan.id == "" || l.plan.started.IsZero() {
		l.plan.started = at
	}
	l.plan.entries = entries
	l.plan.ended = time.Time{}
	if planDone(entries) {
		l.plan.ended = at
	}
	node := l.plan.node(true)
	if l.plan.id != "" {
		l.patch(view.Patch{Op: view.Swap, ID: l.plan.id, Nodes: []view.Node{node}})
		return
	}
	l.plan.id = l.speak(node)
}

// stopPlan leaves a plan the turn ended on as it stood, without a spinner.
func (l *Log) stopPlan() {
	if l.plan.id != "" && l.plan.ended.IsZero() {
		l.patch(view.Patch{Op: view.Swap, ID: l.plan.id, Nodes: []view.Node{l.plan.node(false)}})
	}
	l.plan = planPart{}
}

func planDone(entries []toolview.PlanEntry) bool {
	return len(entries) > 0 && !slices.ContainsFunc(entries, func(e toolview.PlanEntry) bool { return e.Status != planCompleted })
}

const (
	planCompleted  = "completed"
	planInProgress = "in_progress"
)

func (p planPart) node(live bool) view.Node {
	done := 0
	children := make([]view.Node, 0, len(p.entries))
	for _, entry := range p.entries {
		child := view.Node{Kind: view.Text, Text: entry.Content, Marker: "○", Tone: view.Muted}
		switch entry.Status {
		case planCompleted:
			done++
			child.Marker, child.State, child.Tone = "✓", view.Done, view.Dim
		case planInProgress:
			child.Marker, child.Tone = "◇", view.Strong
			if live {
				child.State = view.Running
			}
		}
		children = append(children, child)
	}
	node := view.Node{
		ID: p.id, Kind: view.Block, Class: ClassPlan, Fold: true, Label: "Tasks",
		Detail: fmt.Sprintf("%d of %d done", done, len(p.entries)), Children: children,
	}
	switch {
	case !p.ended.IsZero():
		node.State, node.Took = view.Done, p.ended.Sub(p.started).Milliseconds()
	case live:
		node.State, node.Since = view.Running, view.Millis(p.started)
	default:
		node.Marker = "◇"
	}
	return node
}

func (l *Log) ApplyWorker(activity WorkerActivity, at time.Time) {
	at = eventTime(at)
	at0 := slices.IndexFunc(l.workers, func(w *workerPart) bool { return w.worker == activity.Worker })
	if at0 < 0 {
		if activity.Done {
			return
		}
		w := &workerPart{worker: activity.Worker, label: activity.Label, started: at}
		w.id = l.speak(w.node(nil))
		at0 = len(l.workers)
		l.workers = append(l.workers, w)
	}
	w := l.workers[at0]
	if activity.Done {
		w.ended, w.failed, w.summary = at, activity.Failed, activity.Summary
		l.workers = slices.Delete(l.workers, at0, at0+1)
		l.head(w)
		return
	}
	switch activity.Kind {
	case "thinking":
		l.step(w, thought("", activity.Text))
	case "text":
		l.step(w, view.Node{Kind: view.Markdown, Marker: "●", Text: activity.Text})
	case "tool", "result":
		call := toolview.ToolCall{ToolCallID: activity.ID, Title: activity.Name, Status: acp.ToolStatusInProgress, RawInput: rawArgs(activity.Text)}
		if activity.Kind == "result" {
			call = toolview.ToolCall{ToolCallID: activity.ID, Status: acp.ToolStatusCompleted}
			if activity.Failed {
				call.Status = acp.ToolStatusFailed
			}
			output, err := json.Marshal(activity.Text)
			if err != nil {
				return
			}
			call.RawOutput = output
		}
		part := findCall(w.calls, call)
		if part != nil {
			part.merge(call, at)
			l.patch(view.Patch{Op: view.Swap, ID: part.id, Nodes: []view.Node{l.toolNode(part)}})
			if part.over() {
				w.calls = slices.DeleteFunc(w.calls, func(t *toolPart) bool { return t == part })
			}
			return
		}
		part = &toolPart{started: at}
		part.merge(call, at)
		if !part.over() {
			w.calls = append(w.calls, part)
		}
		w.tools++
		part.id = l.step(w, l.toolNode(part))
		l.head(w)
	}
}

func (l *Log) step(w *workerPart, node view.Node) string {
	w.seq++
	node.ID = w.id + "/" + strconv.Itoa(w.seq)
	w.steps = append(w.steps, node.ID)
	l.patch(view.Patch{Op: view.Add, ID: w.id, Nodes: []view.Node{node}})
	if len(w.steps) > MaxSteps {
		l.patch(view.Patch{Op: view.Drop, ID: w.steps[0]})
		w.steps = w.steps[1:]
	}
	return node.ID
}

func (l *Log) head(w *workerPart) {
	l.patch(view.Patch{Op: view.Head, ID: w.id, Nodes: []view.Node{w.node(nil)}})
}

func (w *workerPart) node(children []view.Node) view.Node {
	node := view.Node{
		ID: w.id, Kind: view.Block, Class: ClassTools, Fold: true, Folded: true, Peek: workerPeek, Tail: true,
		Label: w.label, Detail: toolview.Plural(w.tools, "tool use", "tool uses"), State: view.Running, Since: view.Millis(w.started), Children: children,
	}
	if !w.ended.IsZero() {
		node.State, node.Since, node.Took = view.Done, 0, w.ended.Sub(w.started).Milliseconds()
		if w.failed {
			node.State = view.Failed
		}
		node.Peek, node.Text = 0, w.summary
	}
	return node
}

func rawArgs(text string) json.RawMessage {
	if !json.Valid([]byte(text)) || !strings.HasPrefix(strings.TrimSpace(text), "{") {
		return nil
	}
	return json.RawMessage(text)
}

func (l *Log) FinishTurn() {
	l.grows = ""
	l.stopPlan()
}

func (l *Log) EndUnfinished(at time.Time) {
	for _, part := range l.tools {
		part.call.Status, part.ended = acp.ToolStatusFailed, at
		l.patch(view.Patch{Op: view.Swap, ID: part.id, Nodes: []view.Node{l.toolNode(part)}})
	}
	l.tools = nil
	for _, w := range slices.Clone(l.workers) {
		l.ApplyWorker(WorkerActivity{Worker: w.worker, Done: true, Failed: true, Summary: "ended without a result"}, at)
	}
	l.FinishTurn()
}

func Export(nodes []view.Node) string {
	parts := make([]string, 0, len(nodes))
	for _, node := range nodes {
		switch node.Kind {
		case view.Message:
			parts = append(parts, "> "+strings.ReplaceAll(node.Text, "\n", "\n> "))
		case view.Rule:
			parts = append(parts, "## "+node.Label)
		case view.Block:
			if node.Class == ClassThinking {
				continue
			}
			text := fmt.Sprintf("- **%s** %s", node.Label, node.Detail)
			for _, child := range node.Children {
				if child.Kind == view.Code {
					text += "\n\n```\n" + child.Text + "\n```"
				}
			}
			parts = append(parts, text)
		case view.Image:
			parts = append(parts, "["+node.Label+"]")
		default:
			if node.Text != "" {
				parts = append(parts, node.Text)
			}
		}
	}
	return strings.Join(parts, "\n\n") + "\n"
}

func SameModel(a, b string) bool {
	return a == "" || b == "" || spec.NormalizeModelKey(a) == spec.NormalizeModelKey(b)
}

func ModelName(model string) string {
	if model == "" {
		return "no model"
	}
	if provider, name, ok := strings.Cut(model, "/"); ok {
		return "(" + provider + ") " + name
	}
	return model
}

func ShortenHome(path, home string) string {
	home = strings.TrimSuffix(home, "/")
	if home == "" {
		return path
	}
	if rest, ok := strings.CutPrefix(path, home); ok && (rest == "" || rest[0] == '/') {
		return "~" + rest
	}
	return path
}
