package app

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

const (
	// maxLog is how many parts of a conversation a screen keeps.
	maxLog = 600
	// maxSteps is how many steps of one worker it keeps.
	maxSteps = 60

	toolPeek   = 5
	diffPeek   = 24
	workerPeek = 12

	// Classes of what folds together.
	classTools    = "tools"
	classThinking = "thinking"
)

// Log writes the conversation, as patches to its slot.
type Log struct {
	patch func(view.Patch)
	seq   int
	// ids are the parts on the screen, oldest first.
	ids []string
	// grows is the part that streamed text is added to, of kind growing.
	grows   string
	growing view.Kind

	model, primary string
	// labelled is the model the last parts are known to be of.
	labelled string

	tools   []*toolPart
	plan    string
	workers []*workerPart
	// cwd and home shorten paths.
	cwd, home string
	last      strings.Builder
}

type toolPart struct {
	id             string
	call           ToolCall
	started, ended time.Time
}

func (t *toolPart) over() bool { return ToolTerminal(t.call.Status) }

type workerPart struct {
	id, worker, label string
	tools, seq        int
	steps             []string
	started, ended    time.Time
	failed            bool
	summary           string
	calls             []*toolPart
}

// NewLog writes to patch.
func NewLog(patch func(view.Patch)) *Log { return &Log{patch: patch} }

func (l *Log) next() string {
	l.seq++
	return "n" + itoa(l.seq)
}

// add puts a part at the end. What streamed before it is over.
func (l *Log) add(node view.Node) string {
	if node.ID == "" {
		node.ID = l.next()
	}
	l.grows = ""
	l.ids = append(l.ids, node.ID)
	l.patch(view.Patch{Op: view.Add, Slot: view.Log, Nodes: []view.Node{node}})
	if len(l.ids) > maxLog {
		l.patch(view.Patch{Op: view.Drop, ID: l.ids[0]})
		l.ids = slices.Delete(l.ids, 0, 1)
	}
	return node.ID
}

// said is for a part that is not a model's: the next of a model says whose
// it is again.
func (l *Log) said(node view.Node) {
	l.labelled = ""
	l.add(node)
}

// speak adds a part of the model that is at work, saying which that is when
// it is not the one that leads.
func (l *Log) speak(node view.Node) string {
	if l.model != l.labelled {
		l.labelled = l.model
		if !sameModel(l.model, l.primary) {
			l.add(view.Node{Kind: view.Text, Text: "◆ " + modelName(l.model), Tone: view.Dim, Class: view.Label})
		}
	}
	return l.add(node)
}

// Clear empties the conversation.
func (l *Log) Clear() {
	*l = Log{patch: l.patch, seq: l.seq, model: l.model, primary: l.primary, cwd: l.cwd, home: l.home}
	l.patch(view.Patch{Op: view.Put, Slot: view.Log})
}

// SetModelContext says which model is at work, and which leads.
func (l *Log) SetModelContext(model, primary string) { l.model, l.primary = model, primary }

// SetModel says which model is at work.
func (l *Log) SetModel(model string) { l.model = model }

// SetPrimary says which model leads.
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
	l.add(view.Node{Kind: view.Notice, Text: text, Tone: tone})
}

// PushTable shows rows of a name and a value.
func (l *Log) PushTable(title string, rows []blockRow) {
	cells := make([][]view.Cell, len(rows))
	for i, row := range rows {
		mark, name := view.Cell{Text: row.mark, Tone: view.Muted}, view.Cell{Text: row.label}
		if row.good {
			mark.Tone = view.Success
		}
		if row.accent {
			name.Tone = view.Accent
		}
		cells[i] = []view.Cell{mark, name, {Text: row.value, Tone: view.Dim}}
	}
	l.add(view.Node{Kind: view.Table, Label: title, Rows: cells})
}

// PushImage shows an image.
func (l *Log) PushImage(img llm.Image, name string) {
	l.add(view.Node{Kind: view.Image, Label: name, Lang: img.MediaType, Data: img.Data})
}

func (l *Log) PushBanner(name string) {
	if strings.TrimSpace(name) == "" {
		return
	}
	node := view.Node{Kind: view.Rule, Label: "Stage: " + name}
	if !sameModel(l.model, l.primary) {
		node.Detail = modelName(l.model)
	}
	l.said(node)
}

// PushAssistant shows a whole answer.
func (l *Log) PushAssistant(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	l.keepLast(text, true)
	l.speak(view.Node{Kind: view.Markdown, Marker: "●", Text: text})
}

// AppendAssistant adds to the answer being streamed.
func (l *Log) AppendAssistant(text string) {
	if text == "" {
		return
	}
	if l.grows != "" && l.growing == view.Markdown {
		l.keepLast(text, false)
		l.patch(view.Patch{Op: view.Grow, ID: l.grows, Text: text})
		return
	}
	l.keepLast(text, true)
	l.grows, l.growing = l.speak(view.Node{Kind: view.Markdown, Marker: "●", Text: text}), view.Markdown
}

// AppendThinking adds to the reasoning being streamed.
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
	return view.Node{ID: id, Kind: view.Block, Class: classThinking, Marker: "✻", Label: "Thinking…", Text: text, Tone: view.Muted, Fold: true}
}

// keepLast keeps the last answer, for /copy.
func (l *Log) keepLast(text string, fresh bool) {
	if fresh {
		l.last.Reset()
	}
	if _, err := l.last.WriteString(text); err != nil {
		l.last.Reset()
	}
}

// LastAnswer is the model's last answer.
func (l *Log) LastAnswer() string { return l.last.String() }

// ApplyTool shows a call of a tool, or what became of it.
func (l *Log) ApplyTool(call ToolCall, at time.Time) {
	part := findCall(l.tools, call)
	fresh := part == nil
	if fresh {
		part = &toolPart{started: eventTime(at)}
		if !ToolTerminal(call.Status) {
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

// findCall is the call an update is about: the one with its ID, or the last
// one still going on when either has none.
func findCall(parts []*toolPart, call ToolCall) *toolPart {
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

func (t *toolPart) merge(call ToolCall, at time.Time) {
	mergeTool(&t.call, call)
	if t.over() && t.ended.IsZero() {
		t.ended = eventTime(at)
	}
}

func (l *Log) toolNode(t *toolPart) view.Node {
	node := view.Node{
		ID: t.id, Kind: view.Block, Class: classTools, Fold: true, Folded: true, Peek: toolPeek,
		Label: ToolDisplayName(ToolTitle(t.call)), Detail: ToolArgsLine(t.call.RawInput),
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
	content := strings.TrimRight(ToolBody(t.call), "\n")
	if content == "" {
		return node
	}
	if files, ok := parseUnifiedDiff(content); ok && !failed {
		node.Peek = diffPeek
		for _, file := range files {
			path := l.displayPath(file.path)
			diff := view.Node{Kind: view.Diff, Label: diffSummary(file, path), Lang: file.path, Lines: make([]view.Line, len(file.lines))}
			for i, line := range file.lines {
				diff.Lines[i] = view.Line{Op: string(line.kind), Old: line.old, New: line.new, Text: line.text}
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

// displayPath shortens a path to the working directory, then home.
func (l *Log) displayPath(path string) string {
	if l.cwd != "" {
		if rel, ok := strings.CutPrefix(path, strings.TrimSuffix(l.cwd, "/")+"/"); ok {
			return rel
		}
	}
	return shortenHome(path, l.home)
}

func eventTime(at time.Time) time.Time {
	if at.IsZero() {
		return time.Now()
	}
	return at
}

// ApplyPlan shows the steps the model means to take.
func (l *Log) ApplyPlan(entries []PlanEntry) {
	node := view.Node{ID: l.plan, Kind: view.Text}
	for i, entry := range entries {
		mark, text := view.Span{Text: "○ ", Tone: view.Dim}, view.Span{Text: entry.Content, Tone: view.Muted}
		switch entry.Status {
		case "completed":
			mark = view.Span{Text: "✓ ", Tone: view.Success}
		case "in_progress":
			mark, text.Tone = view.Span{Text: "◐ ", Tone: view.Warning}, view.Plain
		}
		if i > 0 {
			mark.Text = "\n" + mark.Text
		}
		node.Spans = append(node.Spans, mark, text)
	}
	if l.plan != "" {
		l.patch(view.Patch{Op: view.Swap, ID: l.plan, Nodes: []view.Node{node}})
		return
	}
	l.plan = l.speak(node)
}

// ApplyWorker shows a step of a worker, in a block of its own.
func (l *Log) ApplyWorker(activity workerActivityData, at time.Time) {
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
		call := ToolCall{ToolCallID: activity.ID, Title: activity.Name, Status: acp.ToolStatusInProgress, RawInput: rawArgs(activity.Text)}
		if activity.Kind == "result" {
			call = ToolCall{ToolCallID: activity.ID, Status: acp.ToolStatusCompleted}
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

// step adds to what a worker did.
func (l *Log) step(w *workerPart, node view.Node) string {
	w.seq++
	node.ID = w.id + "/" + itoa(w.seq)
	w.steps = append(w.steps, node.ID)
	l.patch(view.Patch{Op: view.Add, ID: w.id, Nodes: []view.Node{node}})
	if len(w.steps) > maxSteps {
		l.patch(view.Patch{Op: view.Drop, ID: w.steps[0]})
		w.steps = w.steps[1:]
	}
	return node.ID
}

// head changes what stands above a worker's steps, which stay.
func (l *Log) head(w *workerPart) {
	l.patch(view.Patch{Op: view.Head, ID: w.id, Nodes: []view.Node{w.node(nil)}})
}

func (w *workerPart) node(children []view.Node) view.Node {
	node := view.Node{
		ID: w.id, Kind: view.Block, Class: classTools, Fold: true, Folded: true, Peek: workerPeek, Tail: true,
		Label: w.label, Detail: plural(w.tools, "tool use", "tool uses"), State: view.Running, Since: view.Millis(w.started), Children: children,
	}
	if !w.ended.IsZero() {
		node.State, node.Since, node.Took = view.Done, 0, w.ended.Sub(w.started).Milliseconds()
		if w.failed {
			node.State = view.Failed
		}
		// What it came to is what is left to see.
		node.Peek, node.Text = 0, w.summary
	}
	return node
}

// rawArgs keeps a model's tool arguments when they are a JSON object, so the
// header can show the key argument; anything else is dropped.
func rawArgs(text string) json.RawMessage {
	if !json.Valid([]byte(text)) || !strings.HasPrefix(strings.TrimSpace(text), "{") {
		return nil
	}
	return json.RawMessage(text)
}

// FinishTurn ends what was streamed and planned.
func (l *Log) FinishTurn() { l.grows, l.plan = "", "" }

// EndUnfinished ends every part that still looks like it is going on.
func (l *Log) EndUnfinished(at time.Time) {
	for _, part := range l.tools {
		part.call.Status, part.ended = acp.ToolStatusFailed, at
		l.patch(view.Patch{Op: view.Swap, ID: part.id, Nodes: []view.Node{l.toolNode(part)}})
	}
	l.tools = nil
	for _, w := range slices.Clone(l.workers) {
		l.ApplyWorker(workerActivityData{Worker: w.worker, Done: true, Failed: true, Summary: "ended without a result"}, at)
	}
	l.FinishTurn()
}

// export is the conversation as a text file.
func export(nodes []view.Node) string {
	parts := make([]string, 0, len(nodes))
	for _, node := range nodes {
		switch node.Kind {
		case view.Message:
			parts = append(parts, "> "+strings.ReplaceAll(node.Text, "\n", "\n> "))
		case view.Rule:
			parts = append(parts, "## "+node.Label)
		case view.Block:
			if node.Class == classThinking {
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
