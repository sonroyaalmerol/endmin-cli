package tui

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/list"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

func newStyles() styles.Styles {
	return styles.New()
}

func enterKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: tea.KeyEnter}
}

func altEnterKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt}
}

func escKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: tea.KeyEscape}
}

func tabKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: tea.KeyTab}
}

func shiftTabKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
}

func newTestApp(t *testing.T) (Model, *fakeBackend, *fakeRun) {
	t.Helper()
	return newTestAppWithContext(t, t.Context())
}

func newTestAppWithContext(t *testing.T, ctx context.Context) (Model, *fakeBackend, *fakeRun) {
	t.Helper()
	run := newFakeRun()
	backend := &fakeBackend{
		run: run,
		models: []core.Model{
			{ID: "test/one", Name: "One"},
			{ID: "test/two", Name: "Two"},
		},
	}
	m := New(ctx, Options{
		Backend: backend,
		Cwd:     "/home/tester/project",
		Home:    "/home/tester",
		Model:   "test/one",
		Effort:  "medium",
		Files: func(context.Context, string) ([]string, error) {
			return []string{"internal/tui/app.go", "parser.go"}, nil
		},
		Branch: func(string) string { return "main" },
	})
	m.listenHook = nil
	m.models = backend.models
	m.ed.focus()
	t.Cleanup(func() { run.sendClosed() })
	return m, backend, run
}

func step(t *testing.T, m Model, msg tea.Msg) Model {
	t.Helper()
	_, cmd := m.Update(msg)
	return drain(t, m, cmd)
}

func sequenceCommands(msg tea.Msg) ([]tea.Cmd, bool) {
	if msg == nil {
		return nil, false
	}
	kind := reflect.TypeOf(msg)
	if kind.Kind() != reflect.Slice || !strings.HasSuffix(kind.String(), ".sequenceMsg") {
		return nil, false
	}
	value := reflect.ValueOf(msg)
	cmds := make([]tea.Cmd, 0, value.Len())
	for i := 0; i < value.Len(); i++ {
		cmd, ok := value.Index(i).Interface().(tea.Cmd)
		if ok {
			cmds = append(cmds, cmd)
		}
	}
	return cmds, true
}

func drain(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	if cmd == nil {
		return m
	}
	result := make(chan tea.Msg, 1)
	go func() { result <- cmd() }()
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	select {
	case msg := <-result:
		if cmds, ok := sequenceCommands(msg); ok {
			for _, nested := range cmds {
				m = drain(t, m, nested)
			}
			return m
		}
		switch value := msg.(type) {
		case nil:
			return m
		case animTickMsg:
			return m
		case tea.BatchMsg:
			for _, nested := range value {
				m = drain(t, m, nested)
			}
			return m
		default:
			return step(t, m, msg)
		}
	case <-timer.C:
		return m
	}
}

func startTestRun(t *testing.T, m Model) Model {
	t.Helper()
	m.ed.setValue("hello")
	m = step(t, m, enterKey())
	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnStart}})
	return m
}

func TestFirstSubmitStartsRun(t *testing.T) {
	m, backend, run := newTestApp(t)
	m.ed.setValue("ship it")
	m = step(t, m, enterKey())

	starts := backend.starts()
	if len(starts) != 1 {
		t.Fatalf("starts = %d, want 1", len(starts))
	}
	task := starts[0]
	if task.Text != "ship it" || task.Model != "test/one" || task.Effort != "medium" {
		t.Fatalf("task = %#v", task)
	}
	if task.Cwd != "/home/tester/project" {
		t.Fatalf("cwd = %q", task.Cwd)
	}
	if m.run != run {
		t.Fatalf("run = %v, want the fake run", m.run)
	}
	if !strings.Contains(stripped(strings.Join(m.committed, "\n")), "ship it") {
		t.Fatalf("committed = %q", m.committed)
	}
}

func TestSubmitSemantics(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)

	m.ed.setValue("steer me")
	m = step(t, m, enterKey())
	m.ed.setValue("follow me")
	m = step(t, m, altEnterKey())

	steers, follows, _, _, _ := run.recorded()
	if len(steers) != 1 || steers[0] != "steer me" {
		t.Fatalf("steers = %#v", steers)
	}
	if len(follows) != 1 || follows[0] != "follow me" {
		t.Fatalf("follows = %#v", follows)
	}
	committed := stripped(strings.Join(m.committed, "\n"))
	if strings.Contains(committed, "steer me") || strings.Contains(committed, "follow me") {
		t.Fatalf("committed = %q, want no queued lines before delivery", committed)
	}
	m = step(t, m, eventMsg{ev: core.Event{
		Type: eventQueueUpdate,
		Data: core.Queue{Steering: []string{"steer me"}, FollowUp: []string{"follow me"}},
	}})
	view := stripped(m.View().Content)
	for _, want := range []string{"Steering", "Follow-up", "steer me", "follow me"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view = %q, want %q", view, want)
		}
	}
	m = step(t, m, eventMsg{ev: core.Event{
		Type: eventUserMessage,
		Data: map[string]any{"text": "steer me", "kind": "steer"},
	}})
	committed = stripped(strings.Join(m.committed, "\n"))
	if strings.Count(committed, "steer me") != 1 {
		t.Fatalf("committed = %q, want one delivered steer", committed)
	}

	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnEnd}})
	m.ed.setValue("next")
	step(t, m, enterKey())
	_, follows, _, _, _ = run.recorded()
	if len(follows) != 2 || follows[1] != "next" {
		t.Fatalf("follows = %#v", follows)
	}
}

func TestStreamingCommitsOnceAtTurnEnd(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	m = step(t, m, eventMsg{ev: messageChunk("Hello, ")})
	m = step(t, m, eventMsg{ev: messageChunk("world")})
	m.ui.tr.RevealAll()

	if view := stripped(m.View().Content); !strings.Contains(view, "Hello, world") {
		t.Fatalf("view = %q", view)
	}
	if !m.working() {
		t.Fatal("model should be busy during the turn")
	}

	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnEnd}})
	joined := stripped(strings.Join(m.committed, "\n"))
	if count := strings.Count(joined, "Hello, world"); count != 1 {
		t.Fatalf("committed %d times: %q", count, joined)
	}
	if !strings.Contains(stripped(m.View().Content), "Hello, world") {
		t.Fatal("the finalized text left the transcript")
	}
	if m.working() {
		t.Fatal("model should be idle after the turn")
	}
}

func longToolCall(status string) core.Event {
	return core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{
		ToolCallID: "call-1",
		Title:      "run tests",
		Kind:       acp.ToolKindExecute,
		Status:     status,
		Content: []acp.ToolCallContent{{
			Type: "content",
			Content: &acp.ContentBlock{
				Type: "text",
				Text: "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight",
			},
		}},
	}}
}

func TestToolBlockCollapsesAndExpands(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	m = step(t, m, eventMsg{ev: longToolCall(acp.ToolStatusPending)})

	view := stripped(m.View().Content)
	if !strings.Contains(view, "run tests") {
		t.Fatalf("view = %q", view)
	}
	if !strings.Contains(view, "… 3 more lines (click or ctrl+o)") {
		t.Fatalf("view = %q, want the collapse hint", view)
	}

	m = step(t, m, ctrlKey('o'))
	view = stripped(m.View().Content)
	if strings.Contains(view, "more lines") {
		t.Fatalf("view = %q, should be expanded", view)
	}
	if !strings.Contains(view, "eight") {
		t.Fatalf("view = %q, want the full body", view)
	}

	m = step(t, m, eventMsg{ev: core.Event{Type: eventToolCallUpdate, Data: acp.ToolCallUpdate{
		ToolCallID: "call-1",
		Status:     acp.ToolStatusCompleted,
	}}})
	if !strings.Contains(stripped(strings.Join(m.committed, "\n")), "✓ run tests") {
		t.Fatalf("committed = %q", m.committed)
	}

	m = step(t, m, eventMsg{ev: core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{
		ToolCallID: "call-2",
		Title:      "broken tool",
		Status:     acp.ToolStatusFailed,
	}}})
	if !strings.Contains(stripped(strings.Join(m.committed, "\n")), "✗ broken tool") {
		t.Fatalf("committed = %q", m.committed)
	}
}

func TestThinkingToggle(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	m = step(t, m, eventMsg{ev: thoughtChunk("secret reasoning")})
	m.ui.tr.RevealAll()
	if view := stripped(m.View().Content); !strings.Contains(view, "secret reasoning") {
		t.Fatalf("view = %q", view)
	}
	m = step(t, m, ctrlKey('t'))
	view := stripped(m.View().Content)
	if strings.Contains(view, "secret reasoning") {
		t.Fatalf("view = %q, want hidden thinking", view)
	}
	if !strings.Contains(view, "Thinking…") {
		t.Fatalf("view = %q, want the label", view)
	}
}

func permissionEvent() core.Event {
	return core.Event{Type: eventPermissionRequest, Data: agent.PermissionPrompt{
		RequestID: "perm-1",
		ToolCall:  acp.ToolCallUpdate{ToolCallID: "call-1", Title: "write the file"},
		Options: []acp.PermissionOption{
			{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
			{OptionID: "reject-once", Name: "Reject", Kind: acp.PermissionRejectOnce},
		},
	}}
}

func TestPermissionSelector(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	m = step(t, m, eventMsg{ev: permissionEvent()})

	view := stripped(m.View().Content)
	if !strings.Contains(view, "write the file") || !strings.Contains(view, "Allow once") {
		t.Fatalf("view = %q", view)
	}

	m = step(t, m, enterKey())
	calls := run.recordedPermissions()
	if len(calls) != 1 || calls[0] != [2]string{"perm-1", "allow-once"} {
		t.Fatalf("permissions = %#v", calls)
	}
	if m.ui.overlay.Len() != 0 {
		t.Fatal("selector should close after the answer")
	}

	m = step(t, m, eventMsg{ev: permissionEvent()})
	m = step(t, m, escKey())
	calls = run.recordedPermissions()
	if len(calls) != 2 || calls[1] != [2]string{"perm-1", "reject-once"} {
		t.Fatalf("permissions = %#v", calls)
	}

	m = step(t, m, eventMsg{ev: permissionEvent()})
	m = step(t, m, eventMsg{ev: core.Event{Type: eventPermissionResolved, Data: agent.PermissionResolved{RequestID: "perm-1"}}})
	if m.ui.overlay.Len() != 0 {
		t.Fatal("resolved permission should dismiss the selector")
	}
}

func TestUIRequests(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)

	selectEvent := core.Event{Type: eventUIRequest, Data: map[string]any{
		"requestId": "ui-1",
		"kind":      "select",
		"title":     "Which stage?",
		"options":   []string{"plan", "execute"},
	}}
	m = step(t, m, eventMsg{ev: selectEvent})
	if view := stripped(m.View().Content); !strings.Contains(view, "Which stage?") {
		t.Fatalf("view = %q", view)
	}
	m = step(t, m, enterKey())
	calls := run.recordedUI()
	if len(calls) != 1 || calls[0].id != "ui-1" || calls[0].value != "plan" || !calls[0].ok {
		t.Fatalf("ui calls = %#v", calls)
	}

	editorEvent := core.Event{Type: eventUIRequest, Data: map[string]any{
		"requestId": "ui-2",
		"kind":      "editor",
		"title":     "Edit the brief",
		"content":   "seed",
	}}
	m = step(t, m, eventMsg{ev: editorEvent})
	if got := m.ed.value(); got != "seed" {
		t.Fatalf("editor = %q, want the seed", got)
	}
	m.ed.setValue("edited")
	m = step(t, m, enterKey())
	calls = run.recordedUI()
	if len(calls) != 2 || calls[1].id != "ui-2" || calls[1].value != "edited" || !calls[1].ok {
		t.Fatalf("ui calls = %#v", calls)
	}
	if got := m.ed.value(); got != "" {
		t.Fatalf("editor = %q, want the restored draft", got)
	}

	m = step(t, m, eventMsg{ev: core.Event{Type: eventUIRequest, Data: map[string]any{
		"requestId": "ui-3",
		"kind":      "select",
		"title":     "Pick",
		"options":   []string{"a"},
	}}})
	step(t, m, escKey())
	calls = run.recordedUI()
	if len(calls) != 3 || calls[2].id != "ui-3" || calls[2].value != "" || calls[2].ok {
		t.Fatalf("ui calls = %#v", calls)
	}
}

func TestEscapeAbortsBusyRun(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	step(t, m, escKey())
	_, _, _, _, aborts := run.recorded()
	if aborts != 1 {
		t.Fatalf("aborts = %d, want 1", aborts)
	}

	idle, _, idleRun := newTestApp(t)
	step(t, idle, escKey())
	_, _, _, _, aborts = idleRun.recorded()
	if aborts != 0 {
		t.Fatalf("idle aborts = %d, want 0", aborts)
	}
}

func TestCtrlCClearsArmsAndQuits(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	m.ed.setValue("draft")
	committed := len(m.committed)
	m = step(t, m, ctrlKey('c'))
	if got := m.ed.value(); got != "" {
		t.Fatalf("editor = %q, want cleared", got)
	}
	if len(m.committed) != committed {
		t.Fatalf("committed = %#v", m.committed)
	}

	m = step(t, m, ctrlKey('c'))
	if !m.exitArmed {
		t.Fatal("ctrl+c should arm the exit")
	}
	if !strings.Contains(stripped(strings.Join(m.committed, "\n")), "press ctrl+c again to exit") {
		t.Fatalf("committed = %#v", m.committed)
	}

	m = step(t, m, ctrlKey('c'))
	if !m.quitting {
		t.Fatal("the second ctrl+c should quit")
	}
	if run.closeCalls == 0 {
		t.Fatal("quit should close the run")
	}
}

func TestCtrlDQuitsWhenEmpty(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ed.setValue("draft")
	m = step(t, m, ctrlKey('d'))
	if m.quitting {
		t.Fatal("ctrl+d must not quit with text")
	}
	m.ed.reset()
	m = step(t, m, ctrlKey('d'))
	if !m.quitting {
		t.Fatal("ctrl+d should quit when empty")
	}
}

func TestCommandsAndFileCompletion(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = step(t, m, filesMsg{files: []string{"internal/tui/app.go", "parser.go"}})

	m = step(t, m, typeKey('/', "/"))
	view := stripped(m.View().Content)
	if !strings.Contains(view, "/model") {
		t.Fatalf("view = %q, want local commands", view)
	}
	m = step(t, m, typeKey('m', "m"))
	m = step(t, m, typeKey('o', "o"))
	if !m.comp.active() || m.comp.items[0].name != "/model" {
		t.Fatalf("completion = %#v", m.comp.items)
	}
	m = step(t, m, tabKey())
	if got := m.ed.value(); got != "/model" {
		t.Fatalf("value = %q", got)
	}

	m.ed.reset()
	names := workflow.Commands()
	m = step(t, m, typeKey('/', "/"))
	for _, char := range "workflow" {
		m = step(t, m, typeKey(char, string(char)))
	}
	if view := stripped(m.View().Content); len(names) == 0 || !strings.Contains(view, "/"+names[0]) {
		t.Fatalf("view = %q, want the workflow commands", view)
	}

	m.ed.reset()
	m = step(t, m, typeKey('@', "@"))
	m = step(t, m, typeKey('p', "p"))
	m = step(t, m, typeKey('a', "a"))
	m = step(t, m, typeKey('r', "r"))
	if !m.comp.active() {
		t.Fatal("expected file completion")
	}
	m = step(t, m, tabKey())
	if got := m.ed.value(); got != "parser.go" {
		t.Fatalf("value = %q", got)
	}
}

func TestFooterShowsContextAndModel(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = step(t, m, eventMsg{ev: core.Event{Type: eventStageUpdate, Data: map[string]any{"stage": 1, "name": "research"}}})
	m = step(t, m, eventMsg{ev: core.Event{Type: eventUsage, Data: acp.UsageUpdate{
		Used: 80,
		Size: 100,
		Meta: &acp.UsageMeta{PromptTokens: 1200, CompletionTokens: 300},
	}}})
	m = step(t, m, eventMsg{ev: core.Event{Type: eventUIStatus, Data: map[string]any{"key": "b", "text": "second"}}})
	m = step(t, m, eventMsg{ev: core.Event{Type: eventUIStatus, Data: map[string]any{"key": "a", "text": "first"}}})

	view := m.View().Content
	plain := stripped(view)
	for _, want := range []string{"~/project (main) • research", "↑1.2k", "↓300", "80%/100", "(test) one • medium", "first second"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("view = %q, want %q", plain, want)
		}
	}
	if !strings.Contains(view, m.st.Base.Warning.Render("80%/100")) {
		t.Fatal("context should use the warning colour")
	}

	m = step(t, m, eventMsg{ev: core.Event{Type: eventUsage, Data: acp.UsageUpdate{Used: 95, Size: 100}}})
	if !strings.Contains(m.View().Content, m.st.Base.Error.Render("95%/100")) {
		t.Fatal("context should use the error colour")
	}
}

func TestEffortAndModelCycling(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)

	m = step(t, m, shiftTabKey())
	_, _, _, efforts, _ := run.recorded()
	if len(efforts) != 1 || efforts[0] != "high" {
		t.Fatalf("efforts = %#v", efforts)
	}

	m = step(t, m, ctrlKey('p'))
	_, _, models, _, _ := run.recorded()
	if len(models) != 1 || models[0] != "test/two" {
		t.Fatalf("models = %#v", models)
	}

	m = step(t, m, ctrlKey('l'))
	if m.ui.topSelector() == nil {
		t.Fatal("expected the model selector")
	}
	m = step(t, m, enterKey())
	_, _, models, _, _ = run.recorded()
	if len(models) != 2 || models[1] != "test/two" {
		t.Fatalf("models = %#v", models)
	}
}

func TestLocalCommands(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)

	m.ed.setValue("/hotkeys")
	m = step(t, m, enterKey())
	hotkeys := stripped(strings.Join(m.committed, "\n"))
	if !strings.Contains(hotkeys, "ctrl+l") || !strings.Contains(hotkeys, "choose the model") {
		t.Fatalf("committed = %#v", m.committed)
	}

	m.ed.setValue("/new")
	m = step(t, m, enterKey())
	if m.run != nil {
		t.Fatal("new session should detach the run")
	}
	if run.closeCalls == 0 {
		t.Fatal("new session should close the run")
	}

	m.ed.setValue("/workflow")
	m = step(t, m, enterKey())
	if !strings.Contains(stripped(strings.Join(m.committed, "\n")), "start a task first") {
		t.Fatalf("committed = %#v", m.committed)
	}
}

func TestInitSubmitsPrompt(t *testing.T) {
	run := newFakeRun()
	backend := &fakeBackend{run: run}
	m := New(t.Context(), Options{
		Backend: backend,
		Cwd:     "/tmp/project",
		Home:    "/tmp",
		Prompt:  "do the thing",
		Files: func(context.Context, string) ([]string, error) {
			return nil, nil
		},
		Branch: func(string) string { return "" },
	})
	m.listenHook = nil
	t.Cleanup(func() { run.sendClosed() })
	drain(t, m, m.Init())
	starts := backend.starts()
	if len(starts) != 1 || starts[0].Text != "do the thing" {
		t.Fatalf("starts = %#v", starts)
	}
}

func execCmds(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if cmds, ok := sequenceCommands(msg); ok {
		var out []tea.Msg
		for _, nested := range cmds {
			out = append(out, execCmds(nested)...)
		}
		return out
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, nested := range batch {
			out = append(out, execCmds(nested)...)
		}
		return out
	}
	if msg == nil {
		return nil
	}
	return []tea.Msg{msg}
}

func TestContextDerivedFromParent(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	m, _, _ := newTestAppWithContext(t, ctx)
	cancel()
	select {
	case <-m.ctx.Done():
	default:
		t.Fatal("the model context should follow the parent")
	}
}

func TestNewSessionCancelsTheOldContext(t *testing.T) {
	m, _, _ := newTestApp(t)
	old := m.ctx
	m = drain(t, m, m.newSession())
	if m.ctx == old {
		t.Fatal("new session should derive a fresh context")
	}
	if m.ctx.Err() != nil {
		t.Fatal("the new session context should be live")
	}
	if old.Err() == nil {
		t.Fatal("the old session context should be cancelled")
	}
}

func TestFollowUpUsesTheContextAtCreation(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	m.ed.setValue("next")
	_, cmd := m.Update(altEnterKey())
	drain(t, m, m.newSession())
	execCmds(cmd)
	errs := run.recordedFollowErrs()
	if len(errs) != 1 || errs[0] == nil {
		t.Fatalf("follow-up contexts = %#v, want the cancelled session context", errs)
	}
}

func TestSecondSubmitWhileStartingQueuesFollowUp(t *testing.T) {
	m, backend, _ := newTestApp(t)
	m.ed.setValue("first")
	_, first := m.Update(enterKey())
	msgs := execCmds(first)
	m.ed.setValue("second")
	_, second := m.Update(enterKey())
	msgs = append(msgs, execCmds(second)...)
	if starts := backend.starts(); len(starts) != 1 {
		t.Fatalf("starts = %d, want 1", len(starts))
	}
	if len(m.pending) != 1 || m.pending[0].text != "second" {
		t.Fatalf("pending = %#v, want the local queued prompt", m.pending)
	}
	if committed := stripped(strings.Join(m.committed, "\n")); strings.Contains(committed, "second") {
		t.Fatalf("committed = %q, want no local line before delivery", committed)
	}
	for _, msg := range msgs {
		if _, ok := msg.(runStartedMsg); ok {
			m = step(t, m, msg)
		}
	}
	if m.run == nil {
		t.Fatal("the run should be attached")
	}
	_, follows, _, _, _ := m.run.(*fakeRun).recorded()
	if len(follows) != 1 || follows[0] != "second" {
		t.Fatalf("follows = %#v", follows)
	}
	if committed := stripped(strings.Join(m.committed, "\n")); strings.Contains(committed, "second") {
		t.Fatalf("committed = %q, want no local line after flush", committed)
	}
	m = step(t, m, eventMsg{ev: core.Event{
		Type: eventUserMessage,
		Data: map[string]any{"text": "second", "kind": "followUp"},
	}})
	if committed := stripped(strings.Join(m.committed, "\n")); strings.Count(committed, "second") != 1 {
		t.Fatalf("committed = %q, want one delivered follow-up", committed)
	}
}

func TestStaleRunStartIsClosed(t *testing.T) {
	m, _, stale := newTestApp(t)
	m.ed.setValue("first")
	_, cmd := m.Update(enterKey())
	msgs := execCmds(cmd)
	m = drain(t, m, m.newSession())
	for _, msg := range msgs {
		if _, ok := msg.(runStartedMsg); ok {
			m = step(t, m, msg)
		}
	}
	if m.run != nil {
		t.Fatal("a stale run must not attach")
	}
	if stale.closeCalls == 0 {
		t.Fatal("a stale run should be closed")
	}
	committed := len(m.committed)
	m = step(t, m, runErrMsg{err: errors.New("stale"), gen: 0})
	if len(m.committed) != committed {
		t.Fatalf("committed = %#v, want a stale error ignored", m.committed)
	}
}

func TestCtrlCPermissionWithoutRejectFallsThrough(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	m = step(t, m, eventMsg{ev: core.Event{Type: eventPermissionRequest, Data: agent.PermissionPrompt{
		RequestID: "perm-2",
		ToolCall:  acp.ToolCallUpdate{ToolCallID: "call-2", Title: "delete the file"},
		Options: []acp.PermissionOption{
			{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
		},
	}}})
	if m.ui.topSelector() == nil {
		t.Fatal("expected the permission selector")
	}
	m = step(t, m, escKey())
	if m.ui.topSelector() == nil {
		t.Fatal("esc should leave a prompt without a reject option open")
	}
	m = step(t, m, ctrlKey('c'))
	if !m.exitArmed {
		t.Fatal("ctrl+c should arm the exit")
	}
	if m.ui.topSelector() == nil {
		t.Fatal("the permission selector should stay open")
	}
	if !strings.Contains(stripped(strings.Join(m.committed, "\n")), "press ctrl+c again to exit") {
		t.Fatalf("committed = %#v", m.committed)
	}
	if permissions := run.recordedPermissions(); len(permissions) != 0 {
		t.Fatalf("permissions = %#v", permissions)
	}
	m = step(t, m, ctrlKey('c'))
	if !m.quitting {
		t.Fatal("the second ctrl+c should quit")
	}
}

func typeText(t *testing.T, m Model, text string) Model {
	t.Helper()
	for _, char := range text {
		m = step(t, m, typeKey(char, string(char)))
	}
	return m
}

func TestSlashCompletionEnterOpensModelSelector(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = typeText(t, m, "/model")
	if !m.comp.active() {
		t.Fatal("expected slash completion while typing /model")
	}
	m = step(t, m, enterKey())
	if sel := m.ui.topSelector(); sel == nil || sel.ID() != dialogModel {
		t.Fatalf("selector = %#v", sel)
	}
	if m.ed.value() != "" {
		t.Fatalf("editor = %q", m.ed.value())
	}
}

func TestSlashCompletionPartialEnterSubmits(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = typeText(t, m, "/mo")
	m = step(t, m, enterKey())
	if sel := m.ui.topSelector(); sel == nil || sel.ID() != dialogModel {
		t.Fatalf("selector = %#v", sel)
	}
}

func TestCompletionEscKeepsText(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = typeText(t, m, "/mo")
	if !m.comp.active() {
		t.Fatal("expected slash completion")
	}
	m = step(t, m, escKey())
	if m.ui.comp.active() {
		t.Fatal("esc should close the completion")
	}
	if m.ed.value() != "/mo" {
		t.Fatalf("editor = %q", m.ed.value())
	}
	m = step(t, m, escKey())
	if m.ui.comp.active() {
		t.Fatal("esc should not reopen the completion")
	}
	m = step(t, m, typeKey('d', "d"))
	if m.ed.value() != "/mod" {
		t.Fatalf("editor = %q", m.ed.value())
	}
	if !m.ui.comp.active() {
		t.Fatal("the next edit should reopen the completion")
	}
	if item, ok := m.ui.comp.selected(); !ok || item.name != "/model" {
		t.Fatalf("selected = %#v %v", item, ok)
	}
}

func TestCompletionMidTextDoesNotOpen(t *testing.T) {
	m, backend, _ := newTestApp(t)
	m = typeText(t, m, "hello /mo")
	if m.comp.active() {
		t.Fatal("slash completion should not open mid-text")
	}
	step(t, m, enterKey())
	starts := backend.starts()
	if len(starts) != 1 {
		t.Fatalf("starts = %d, want 1", len(starts))
	}
	if starts[0].Text != "hello /mo" {
		t.Fatalf("task = %#v", starts[0])
	}
}

func TestBatchEventsMatchSingleEvents(t *testing.T) {
	evs := []core.Event{messageChunk("alpha "), messageChunk("beta"), thoughtChunk("gamma")}
	single, _, _ := newTestApp(t)
	single = startTestRun(t, single)
	for _, ev := range evs {
		single = step(t, single, eventMsg{ev: ev})
	}
	batch, _, _ := newTestApp(t)
	batch = startTestRun(t, batch)
	batch = step(t, batch, eventsMsg{evs: evs})
	single.ui.tr.RevealAll()
	batch.ui.tr.RevealAll()
	if got, want := stripped(batch.tr.Render(batch.width)), stripped(single.tr.Render(single.width)); got != want {
		t.Fatalf("batch render = %q, want %q", got, want)
	}
}

func TestAppTickArmsOnlyWhileLive(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.animArmed = false
	if cmd := m.ui.ensureAnim(); cmd != nil {
		t.Fatal("an idle app should not arm the ticker")
	}
	m = startTestRun(t, m)
	if !m.animArmed {
		t.Fatal("a running turn should arm the ticker")
	}
	m.ui.animArmed = true
	if cmd := m.ui.ensureAnim(); cmd != nil {
		t.Fatal("a pending tick should not arm a second chain")
	}
}

func TestAnimClockArmsOnPendingStart(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.animArmed = false
	if cmd := m.ui.ensureAnim(); cmd != nil {
		t.Fatal("an idle app should not arm the animation clock")
	}
	m.startPend = true
	if cmd := m.ui.ensureAnim(); cmd == nil {
		t.Fatal("a pending start should arm the animation clock")
	}
	if !m.animArmed {
		t.Fatal("the animation clock should be marked armed")
	}
}

func TestStartTaskArmsTheTicker(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.animArmed = false
	cmd := m.ui.startTask(core.Task{Text: "demo", Cwd: "/home/tester/project"})
	if cmd == nil {
		t.Fatal("startTask returned no command")
	}
	if !m.ui.animArmed {
		t.Fatal("startTask did not arm the ticker")
	}
	if !m.ui.working() {
		t.Fatal("startTask did not enter the working state")
	}
}

func TestAppTickAdvancesReveal(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	m = step(t, m, eventMsg{ev: messageChunk("abcdefghijklmnopqrstuvwxyz")})
	m.ui.animArmed = true
	before := firstShown(t, m.ui.tr)
	m = step(t, m, animTickMsg{gen: m.ui.animGen})
	after := firstShown(t, m.ui.tr)
	if after <= before {
		t.Fatalf("shown = %d, want more than %d", after, before)
	}
}

func TestWorkingTracksRunActivityWithoutTurns(t *testing.T) {
	m, _, run := newTestApp(t)
	m.ui.run = run
	if m.working() {
		t.Fatal("an attached run with no activity should be idle")
	}
	m = step(t, m, eventMsg{ev: messageChunk("hello")})
	if !m.working() {
		t.Fatal("agent activity should mark the run as working")
	}
	if m.workStart.IsZero() {
		t.Fatal("the working timer should start on the idle to busy edge")
	}
}

func TestRunClosedClearsWorking(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	if !m.working() {
		t.Fatal("a running turn should be working")
	}
	sub := m.sub
	m = step(t, m, runClosedMsg{sub: sub})
	if m.working() {
		t.Fatal("a closed run should not be working")
	}
	if !m.workStart.IsZero() {
		t.Fatal("the working timer should reset when the run goes idle")
	}
}

func TestWorkingRuleShowsElapsed(t *testing.T) {
	m, _, _ := newTestApp(t)
	base := time.Unix(1700000000, 0)
	m.now = func() time.Time { return base }
	m.startPend = true
	m.workStart = base.Add(-12 * time.Second)
	got := stripped(m.rule())
	if !strings.Contains(got, "Working… 12s") {
		t.Fatalf("rule = %q, want the elapsed working label", got)
	}
	if !strings.HasPrefix(got, "── ") {
		t.Fatalf("rule = %q, want the rule prefix", got)
	}
	if rows := common.VisualRows(m.rule(), m.width); rows != 1 {
		t.Fatalf("rule rows = %d, want 1", rows)
	}
	m.startPend = false
	m.workStart = time.Time{}
	if got := stripped(m.rule()); strings.Contains(got, "Working") {
		t.Fatalf("rule = %q, want a plain rule when idle", got)
	}
}

func transitionEvent(active bool, label string) eventMsg {
	return eventMsg{ev: core.Event{Type: eventTransition, Data: map[string]any{
		"active": active,
		"label":  label,
	}}}
}

func TestTransitionKeepsTheLoaderAliveBetweenTurns(t *testing.T) {
	m, _, _ := newTestApp(t)
	base := time.Unix(1700000000, 0)
	m.now = func() time.Time { return base }
	m = startTestRun(t, m)
	if m.turns != 1 {
		t.Fatalf("turns = %d, want 1", m.turns)
	}
	started := m.workStart
	if !started.Equal(base) {
		t.Fatalf("workStart = %v, want %v", started, m.workStart)
	}

	m = step(t, m, transitionEvent(true, "Design"))
	if !m.transitioning || m.transitionLabel != "Design" {
		t.Fatalf("transitioning = %v label = %q, want the announced stage", m.transitioning, m.transitionLabel)
	}

	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnEnd}})
	if m.turns != 0 {
		t.Fatalf("turns = %d, want 0", m.turns)
	}
	if !m.working() {
		t.Fatal("the loading indicator stopped during the transition gap")
	}
	if !m.workStart.Equal(started) {
		t.Fatalf("workStart = %v, want the original %v", m.workStart, started)
	}
	if !m.transitioning || m.transitionLabel != "Design" {
		t.Fatalf("turn end lost the transition: %v %q", m.transitioning, m.transitionLabel)
	}

	m.now = func() time.Time { return base.Add(5 * time.Second) }
	got := stripped(m.rule())
	if !strings.Contains(got, "Transitioning to Design… 5s") {
		t.Fatalf("rule = %q, want the transition label", got)
	}
	if strings.Contains(got, "Working") {
		t.Fatalf("rule = %q, want no working label during the gap", got)
	}

	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnStart}})
	if m.transitioning || m.transitionLabel != "" {
		t.Fatalf("turn start kept the transition: %v %q", m.transitioning, m.transitionLabel)
	}
	if !m.working() {
		t.Fatal("turn start should keep working")
	}
	if !m.workStart.Equal(started) {
		t.Fatalf("workStart = %v, want the original %v across the transition", m.workStart, started)
	}
	if got := stripped(m.rule()); !strings.Contains(got, "Working… 5s") {
		t.Fatalf("rule = %q, want the working label back", got)
	}
}

func TestTransitionRuleFallsBackWithoutLabel(t *testing.T) {
	m, _, _ := newTestApp(t)
	base := time.Unix(1700000000, 0)
	m.now = func() time.Time { return base }
	m = startTestRun(t, m)
	m = step(t, m, transitionEvent(true, ""))
	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnEnd}})
	m.now = func() time.Time { return base.Add(3 * time.Second) }
	if got := stripped(m.rule()); !strings.Contains(got, "Transitioning… 3s") {
		t.Fatalf("rule = %q, want the unlabelled transition", got)
	}
}

func TestTransitionRuleFallsBackOnNarrowWidths(t *testing.T) {
	m, _, _ := newTestApp(t)
	base := time.Unix(1700000000, 0)
	m.now = func() time.Time { return base }
	m = startTestRun(t, m)
	m = step(t, m, transitionEvent(true, "Design"))
	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnEnd}})
	m.now = func() time.Time { return base.Add(5 * time.Second) }
	m.resize(styles.MinWidth)
	m.lay = testLayout(styles.MinWidth, 20)
	got := m.rule()
	if rows := common.VisualRows(got, styles.MinWidth); rows != 1 {
		t.Fatalf("rule rows = %d, want 1", rows)
	}
	if text := stripped(got); !strings.Contains(text, "5s") {
		t.Fatalf("rule = %q, want the elapsed fallback", text)
	}
	if text := stripped(got); strings.Contains(text, "Transitioning to Design") {
		t.Fatalf("rule = %q, want a narrower label", text)
	}
}

func TestTransitionClearsOnNonAdvancingExits(t *testing.T) {
	exits := []struct {
		name string
		msg  func(m Model) tea.Msg
	}{
		{name: "transition false", msg: func(Model) tea.Msg { return transitionEvent(false, "") }},
		{name: "event error", msg: func(Model) tea.Msg {
			return eventMsg{ev: core.Event{Type: eventError, Data: map[string]any{"message": "boom"}}}
		}},
		{name: "ui request", msg: func(Model) tea.Msg {
			return eventMsg{ev: core.Event{Type: eventUIRequest, Data: map[string]any{
				"requestId": "ui-1",
				"kind":      "select",
				"title":     "Pick",
				"options":   []string{"a"},
			}}}
		}},
		{name: "run closed", msg: func(m Model) tea.Msg { return runClosedMsg{sub: m.sub} }},
		{name: "run error", msg: func(m Model) tea.Msg {
			return runErrMsg{err: errors.New("boom"), gen: m.gen}
		}},
	}
	for _, exit := range exits {
		t.Run(exit.name, func(t *testing.T) {
			m, _, _ := newTestApp(t)
			base := time.Unix(1700000000, 0)
			m.now = func() time.Time { return base }
			m = startTestRun(t, m)
			m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnEnd}})
			m = step(t, m, transitionEvent(true, "Design"))
			if !m.working() || !m.transitioning {
				t.Fatalf("working = %v transitioning = %v, want the gap to load", m.working(), m.transitioning)
			}
			m = step(t, m, exit.msg(m))
			if m.transitioning || m.transitionLabel != "" {
				t.Fatalf("transitioning = %v label = %q, want a cleared gap", m.transitioning, m.transitionLabel)
			}
			if m.working() {
				t.Fatal("the loading indicator kept running after a non-advancing exit")
			}
			if !m.workStart.IsZero() {
				t.Fatalf("workStart = %v, want a reset timer", m.workStart)
			}
		})
	}
}

func TestContentRowsEqualBusyAndIdle(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.resize(120)
	m.height = 40
	idle := common.VisualRows(m.content(), m.width)
	m.startPend = true
	m.syncWork()
	busy := common.VisualRows(m.content(), m.width)
	if idle != busy {
		t.Fatalf("busy rows = %d, idle rows = %d, want the same", busy, idle)
	}
}

func TestContentClipsLiveRegionToHeight(t *testing.T) {
	sizes := []struct {
		name string
		w    int
		h    int
	}{{"120x40", 120, 40}, {"40x20", 40, 20}}
	for _, size := range sizes {
		t.Run(size.name, func(t *testing.T) {
			m, _, _ := newTestApp(t)
			m.resize(size.w)
			m.height = size.h
			m.relayout()
			applyEvent(m.ui.tr, messageChunk(strings.Repeat("a long line of live assistant text that keeps streaming\n", 200)))
			m.ui.tr.RevealAll()
			if rows := common.VisualRows(m.content(), size.w); rows > size.h {
				t.Fatalf("content rows = %d, want at most %d", rows, size.h)
			}
			view := m.view()
			if rows := common.VisualRows(view, size.w); rows != size.h {
				t.Fatalf("view rows = %d, want %d", rows, size.h)
			}
			lines := strings.Split(view, "\n")
			if !strings.Contains(stripped(lines[len(lines)-1]), "(test) one") {
				t.Fatalf("last line = %q, want the footer", stripped(lines[len(lines)-1]))
			}
			tail := strings.Join(lines[max(len(lines)-5, 0):], "\n")
			if !strings.Contains(stripped(tail), "───") {
				t.Fatalf("tail = %q, want the editor rules above the footer", stripped(tail))
			}
			m.ui.tr.Clear()
			shrunk := m.view()
			if rows := common.VisualRows(shrunk, size.w); rows != size.h {
				t.Fatalf("shrunk view rows = %d, want %d", rows, size.h)
			}
			shrinkLines := strings.Split(shrunk, "\n")
			if !strings.Contains(stripped(shrinkLines[len(shrinkLines)-1]), "(test) one") {
				t.Fatalf("shrunk last line = %q, want the footer", stripped(shrinkLines[len(shrinkLines)-1]))
			}
		})
	}
}

func TestUserModelSwitchUpdatesPrimary(t *testing.T) {
	m := New(t.Context(), Options{Model: "gemini-4-neon-medium", Driver: agyDriverName})
	m.applyActiveModel("sess-a", "gemini-4-neon-medium")
	m.applyModel("gemini-4-neon-high")
	if m.primary != "gemini-4-neon-high" {
		t.Fatalf("primary = %q, want the switched model", m.primary)
	}
	if got := m.modelFor("sess-a"); got != "gemini-4-neon-high" {
		t.Fatalf("active session model = %q, want the switched model", got)
	}
	m.handleEvent(messageChunk("after the switch"))
	m.tr.RevealAll()
	m.tr.FinishTurn()
	if text := stripped(m.tr.Render(m.width)); strings.Contains(text, "◆") {
		t.Fatalf("block after the switch was labelled: %q", text)
	}
}

func TestStageBannerShowsTheAnnouncedModel(t *testing.T) {
	m := New(t.Context(), Options{Model: "gemini-4-carbon", Driver: agyDriverName})
	m.handleEvent(core.Event{Type: eventModelUpdate, SessionID: "sess-a", Data: modelUpdateData{Model: "gemini-4-neon-low"}})
	m.handleEvent(core.Event{Type: eventStageUpdate, SessionID: "sess-a", Data: stageUpdateData{Name: "research"}})
	text := stripped(m.ui.tr.Render(m.width))
	if !strings.Contains(text, "── Stage: research · (antigravity) gemini-4-neon-low ") {
		t.Fatalf("banner = %q", text)
	}
	m.handleEvent(core.Event{Type: eventModelUpdate, SessionID: "sess-a", Data: modelUpdateData{Model: "gemini-4-neon-high"}})
	text = stripped(m.ui.tr.Render(m.width))
	if !strings.Contains(text, "── Stage: research · (antigravity) gemini-4-neon-high ") {
		t.Fatalf("banner after failover = %q", text)
	}
}

func TestModelUpdateTracksSessionsAndPrimaryFallback(t *testing.T) {
	m := New(t.Context(), Options{})
	m.handleEvent(core.Event{Type: eventModelUpdate, SessionID: "sess-a", Data: modelUpdateData{Model: "gemini-4-neon-medium"}})
	if m.model != "gemini-4-neon-medium" || m.primary != "gemini-4-neon-medium" {
		t.Fatalf("model = %q primary = %q", m.model, m.primary)
	}
	m.handleEvent(core.Event{Type: eventModelUpdate, SessionID: "sess-b", Data: modelUpdateData{Model: "gemini-4-neon-high"}})
	if m.primary != "gemini-4-neon-medium" {
		t.Fatalf("primary = %q, want the fallback model", m.primary)
	}
	if got := m.modelFor("sess-a"); got != "gemini-4-neon-medium" {
		t.Fatalf("session model = %q", got)
	}
	if got := m.modelFor("sess-b"); got != "gemini-4-neon-high" {
		t.Fatalf("session model = %q", got)
	}
}

func firstShown(t *testing.T, tr interface{ Items() []list.Item }) int {
	t.Helper()
	for _, item := range tr.Items() {
		shower, ok := item.(interface{ Shown() int })
		if ok {
			return shower.Shown()
		}
	}
	t.Fatal("the transcript has no revealable item")
	return 0
}

func pressKey(code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code}
}

func TestQueuedPromptsKeepArrivalOrder(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	first := core.Event{Type: eventUIRequest, Data: map[string]any{
		"requestId": "ui-first",
		"kind":      "select",
		"title":     "First",
		"options":   []string{"a"},
	}}
	second := core.Event{Type: eventUIRequest, Data: map[string]any{
		"requestId": "ui-second",
		"kind":      "select",
		"title":     "Second",
		"options":   []string{"b"},
	}}
	m = step(t, m, eventMsg{ev: first})
	m = step(t, m, eventMsg{ev: second})
	if view := stripped(m.View().Content); !strings.Contains(view, "First") || strings.Contains(view, "Second") {
		t.Fatalf("view = %q", view)
	}
	if len(m.ui.prompts) != 1 {
		t.Fatalf("queued = %d, want 1", len(m.ui.prompts))
	}
	m = step(t, m, enterKey())
	if view := stripped(m.View().Content); !strings.Contains(view, "Second") {
		t.Fatalf("view = %q, want the queued prompt", view)
	}
	m = step(t, m, enterKey())
	if len(m.ui.prompts) != 0 || m.ui.overlay.Len() != 0 {
		t.Fatalf("queued = %d dialogs = %d", len(m.ui.prompts), m.ui.overlay.Len())
	}
	calls := run.recordedUI()
	if len(calls) != 2 || calls[0].id != "ui-first" || calls[1].id != "ui-second" {
		t.Fatalf("ui calls = %#v", calls)
	}
}
