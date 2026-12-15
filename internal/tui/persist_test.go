package tui

import (
	tea "charm.land/bubbletea/v2"
	"context"
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sentinelText = "sentinel-marker"

func newPersistApp(t *testing.T, opts Options) (Model, *fakeBackend, *fakeRun) {
	t.Helper()
	run := newFakeRun()
	run.checkpoint = core.Checkpoint{
		SessionID:     "sess-1",
		WorkflowRunID: "run-1",
		Stage:         1,
		Live:          true,
		Model:         "test/one",
		Effort:        "medium",
		Entries:       []core.Entry{{Type: "marker", Data: json.RawMessage(`{"id":"run-1","stage":1}`)}},
	}
	backend := &fakeBackend{run: run, models: []core.Model{{ID: "test/one", Name: "One"}}}
	cwd := opts.Cwd
	if cwd == "" {
		cwd = t.TempDir()
	}
	base := Options{
		Backend:  backend,
		Cwd:      cwd,
		Home:     t.TempDir(),
		Model:    "test/one",
		Effort:   "medium",
		Files:    func(context.Context, string) ([]string, error) { return []string{"main.go"}, nil },
		Branch:   func(string) string { return "main" },
		Sessions: opts.Sessions,
		Continue: opts.Continue,
		Resume:   opts.Resume,
		Prompt:   opts.Prompt,
		AgentDir: opts.AgentDir,
	}
	m := New(t.Context(), base)
	m.listenHook = nil
	m.models = backend.models
	m.ed.focus()
	t.Cleanup(func() { run.sendClosed() })
	u := m.ui
	t.Cleanup(func() { u.closeJournal(false) })
	return m, backend, run
}

func waitForLog(t *testing.T, path string, cond func(settings.SessionLog) bool) settings.SessionLog {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		log, err := settings.ReadSession(path)
		if err != nil {
			t.Fatalf("session.Read: %v", err)
		}
		if cond(log) || time.Now().After(deadline) {
			return log
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func appendSentinel(t *testing.T, m Model, text string) {
	t.Helper()
	if m.journal == nil {
		t.Fatal("no journal to append to")
	}
	raw, err := json.Marshal(savedBlock{Kind: kindNotice, Text: text})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.journal.AppendBlock(raw); err != nil {
		t.Fatal(err)
	}
}

func waitSentinel(t *testing.T, path, text string) settings.SessionLog {
	t.Helper()
	return waitForLog(t, path, func(log settings.SessionLog) bool {
		if len(log.Blocks) == 0 {
			return false
		}
		return strings.Contains(string(log.Blocks[len(log.Blocks)-1]), text)
	})
}

func savedBlocksOf(t *testing.T, path string) []savedBlock {
	t.Helper()
	log, err := settings.ReadSession(path)
	if err != nil {
		t.Fatalf("session.Read: %v", err)
	}
	blocks := make([]savedBlock, 0, len(log.Blocks))
	for _, raw := range log.Blocks {
		var saved savedBlock
		if err := json.Unmarshal(raw, &saved); err != nil {
			t.Fatalf("block: %v", err)
		}
		blocks = append(blocks, saved)
	}
	return blocks
}

func TestPersistFirstSubmitCreatesJournal(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	m, _, _ := newPersistApp(t, Options{Sessions: store})

	m.ed.setValue("ship the parser")
	m = step(t, m, enterKey())
	if m.journal == nil {
		t.Fatal("the first submit should create a journal")
	}
	path := m.journal.Path()

	log := waitForLog(t, path, func(log settings.SessionLog) bool {
		return len(log.Blocks) > 0 && len(log.Checkpoint) > 0
	})
	if log.Header.Title != "ship the parser" {
		t.Fatalf("title = %q", log.Header.Title)
	}
	if len(log.Blocks) == 0 {
		t.Fatal("the committed user block should be persisted")
	}
	if len(log.Checkpoint) == 0 {
		t.Fatal("a checkpoint should be persisted after the run starts")
	}
	if log.Interrupted {
		t.Fatal("no turn is running yet")
	}

	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnStart}})
	m = step(t, m, eventMsg{ev: messageChunk("the answer")})
	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnEnd}})

	m.ed.setValue("/new")
	m = step(t, m, enterKey())
	if m.journal != nil {
		t.Fatal("/new should close the journal")
	}
	log = waitForLog(t, path, func(log settings.SessionLog) bool {
		return log.Clean
	})
	if !log.Clean {
		t.Fatal("/new should write a close record")
	}
	if log.Interrupted {
		t.Fatal("the turn ended before /new")
	}
	blocks := savedBlocksOf(t, path)
	found := false
	for _, block := range blocks {
		if block.Kind == kindAssistant && strings.Contains(block.Text, "the answer") {
			found = true
		}
	}
	if !found {
		t.Fatalf("blocks = %#v, want the assistant answer", blocks)
	}
}

func TestPersistOutputAcceptedHandoff(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	m, _, _ := newPersistApp(t, Options{Sessions: store})
	m.ed.setValue("ship the parser")
	m = step(t, m, enterKey())
	path := m.journal.Path()

	handoff := "## Findings\n\nthe handoff body"
	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnStart}})
	m = step(t, m, eventMsg{ev: outputAccepted(handoff)})
	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnEnd}})

	blocks := waitForLog(t, path, func(log settings.SessionLog) bool {
		return len(log.Blocks) > 0 && savedBlocksContain(log.Blocks, "the handoff body")
	}).Blocks
	found := false
	for _, raw := range blocks {
		var saved savedBlock
		if err := json.Unmarshal(raw, &saved); err != nil {
			t.Fatalf("block: %v", err)
		}
		if saved.Kind == kindAssistant && saved.Text == handoff {
			found = true
		}
	}
	if !found {
		t.Fatalf("blocks = %v, want the handoff assistant block", blocks)
	}
	if !strings.Contains(m.ui.lastAssistant, "the handoff body") {
		t.Fatalf("last assistant = %q", m.ui.lastAssistant)
	}

	m.ed.setValue("/new")
	m = step(t, m, enterKey())

	resumed, _, _ := newPersistApp(t, Options{Sessions: store, Cwd: m.opts.Cwd, Continue: true})
	cmd := resumed.initialResume()
	if cmd == nil {
		t.Fatal("continue should return a command")
	}
	for _, msg := range execCmds(cmd) {
		resumed = step(t, resumed, msg)
	}
	if !strings.Contains(resumed.ui.lastAssistant, "the handoff body") {
		t.Fatalf("restored last assistant = %q", resumed.ui.lastAssistant)
	}
	if text := stripped(resumed.ui.tr.RenderAll(resumed.width)); !strings.Contains(text, "Findings") {
		t.Fatalf("replay = %q, want the replayed handoff", text)
	}
}

func savedBlocksContain(raws []json.RawMessage, want string) bool {
	for _, raw := range raws {
		if strings.Contains(string(raw), want) {
			return true
		}
	}
	return false
}

func TestContinueReplaysAndResumes(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	cwd := t.TempDir()
	journal, err := store.Create(cwd, nil, "earlier prompt")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	path := journal.Path()
	block, err := json.Marshal(savedBlock{Kind: kindAssistant, Text: "earlier answer"})
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.AppendBlock(block); err != nil {
		t.Fatal(err)
	}
	checkpoint, err := json.Marshal(savedCheckpoint{
		Checkpoint: core.Checkpoint{
			SessionID:    "sess-1",
			Stage:        2,
			Live:         true,
			Entries:      []core.Entry{{Type: "marker", Data: json.RawMessage(`{"id":"run-1","stage":2}`)}},
			WorkflowType: "coding",
		},
		Model:  "test/one",
		Effort: "high",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.AppendCheckpoint(checkpoint); err != nil {
		t.Fatal(err)
	}
	if err := journal.TurnStart(); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}

	m, backend, _ := newPersistApp(t, Options{Sessions: store, Cwd: cwd, Continue: true})
	cmd := m.initialResume()
	if cmd == nil {
		t.Fatal("continue should return a command")
	}
	msgs := execCmds(cmd)
	if text := stripped(m.ui.tr.RenderAll(m.width)); !strings.Contains(text, "earlier answer") {
		t.Fatalf("replay = %q, want the saved blocks", text)
	}
	for _, msg := range msgs {
		m = step(t, m, msg)
	}

	starts := backend.starts()
	if len(starts) != 1 {
		t.Fatalf("starts = %d, want 1", len(starts))
	}
	task := starts[0]
	if task.Resume == nil {
		t.Fatal("the task should carry a resume request")
	}
	if task.Resume.SessionID != "sess-1" {
		t.Fatalf("resume session = %q", task.Resume.SessionID)
	}
	if !task.Resume.Interrupted {
		t.Fatal("the saved turn was interrupted")
	}
	if task.Resume.WorkflowType != "coding" {
		t.Fatalf("resume workflow type = %q, want coding", task.Resume.WorkflowType)
	}
	if len(task.Resume.Entries) != 1 || task.Resume.Entries[0].Type != "marker" {
		t.Fatalf("resume entries = %#v", task.Resume.Entries)
	}
	if task.Effort != "high" {
		t.Fatalf("effort = %q, want the saved effort", task.Effort)
	}
	if m.journal == nil || m.journal.Path() != path {
		t.Fatalf("journal = %v, want %q", m.journal, path)
	}
	if m.run == nil {
		t.Fatal("the resumed run should be attached")
	}
}

func TestResumeSelectorAndScope(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	cwdA := t.TempDir()
	cwdB := t.TempDir()
	first, err := store.Create(cwdA, nil, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	firstPath := first.Path()
	if err := first.Close(true); err != nil {
		t.Fatal(err)
	}
	second, err := store.Create(cwdB, nil, "beta")
	if err != nil {
		t.Fatal(err)
	}
	secondPath := second.Path()
	if err := second.Close(true); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := os.Chtimes(firstPath, now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(secondPath, now, now); err != nil {
		t.Fatal(err)
	}

	m, backend, _ := newPersistApp(t, Options{Sessions: store, Cwd: cwdA})
	m.ed.setValue("/resume")
	m = step(t, m, enterKey())
	if m.ui.topSelector() == nil || m.ui.topSelector().ID() != dialogResume {
		t.Fatal("expected the resume selector")
	}
	if len(m.ui.topSelector().Items()) != 1 || m.ui.topSelector().Items()[0].ID != firstPath {
		t.Fatalf("items = %#v, want only the current directory", m.ui.topSelector().Items())
	}
	m = step(t, m, tabKey())
	if m.ui.topSelector() == nil || len(m.ui.topSelector().Items()) != 2 {
		t.Fatalf("items = %#v, want every directory", m.ui.topSelector().Items())
	}
	if m.ui.topSelector().Items()[0].ID != secondPath {
		t.Fatalf("items = %#v, want the newest first", m.ui.topSelector().Items())
	}
	m = step(t, m, enterKey())
	if m.journal == nil || m.journal.Path() != secondPath {
		t.Fatalf("journal = %v, want %q", m.journal, secondPath)
	}
	starts := backend.starts()
	if len(starts) != 1 || starts[0].Resume == nil {
		t.Fatalf("starts = %#v, want a resumed run", starts)
	}
}

func TestResumeInUseSessionNotices(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	cwd := t.TempDir()
	journal, err := store.Create(cwd, nil, "busy")
	if err != nil {
		t.Fatal(err)
	}
	path := journal.Path()
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}
	held, _, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := held.Close(false); err != nil {
			t.Errorf("close held journal: %v", err)
		}
	})

	m, backend, _ := newPersistApp(t, Options{Sessions: store, Cwd: cwd})
	m.ed.setValue("/resume")
	m = step(t, m, enterKey())
	if m.ui.topSelector() == nil || len(m.ui.topSelector().Items()) != 1 {
		t.Fatalf("items = %#v", m.ui.topSelector())
	}
	if !strings.Contains(m.ui.topSelector().Items()[0].Label, inUseSuffix) {
		t.Fatalf("label = %q, want the in-use marker", m.ui.topSelector().Items()[0].Label)
	}
	m = step(t, m, enterKey())
	if !strings.Contains(stripped(strings.Join(m.committed, "\n")), "session is open in another endmin-cli") {
		t.Fatalf("committed = %#v", m.committed)
	}
	if len(backend.starts()) != 0 {
		t.Fatal("an in-use session must not start a run")
	}
}

func TestContinueInUseSessionNotices(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	cwd := t.TempDir()
	journal, err := store.Create(cwd, nil, "busy")
	if err != nil {
		t.Fatal(err)
	}
	path := journal.Path()
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}
	held, _, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := held.Close(false); err != nil {
			t.Errorf("close held journal: %v", err)
		}
	})

	m, backend, _ := newPersistApp(t, Options{Sessions: store, Cwd: cwd, Continue: true})
	// initialResume reports the in-use journal through a notice it commits
	// itself, which is why this does not require a non-nil command.
	if cmd := m.initialResume(); cmd != nil {
		for _, msg := range execCmds(cmd) {
			m = step(t, m, msg)
		}
	}
	text := stripped(strings.Join(m.committed, "\n"))
	if !strings.Contains(text, "session is open in another endmin-cli") {
		t.Fatalf("committed = %#v, want the in-use notice", m.committed)
	}
	if strings.Contains(text, "no previous session; starting new") {
		t.Fatalf("committed = %#v, an in-use session is not a missing one", m.committed)
	}
	if len(backend.starts()) != 0 {
		t.Fatalf("starts = %d, an in-use session must not start a run", len(backend.starts()))
	}
}

// TestContinueTOCTOUOpenRaceNotices covers the window between the advisory
// Latest/InUse probe and the real open: the listing sees a free journal, another
// process takes the lock before resumeFrom runs, and Store.Open must still
// report ErrInUse instead of starting a run on someone else's journal.
func TestContinueTOCTOUOpenRaceNotices(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	cwd := t.TempDir()
	journal, err := store.Create(cwd, nil, "busy")
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}

	latest, err := store.Latest(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if latest == nil {
		t.Fatal("Latest = nil, want the seeded journal")
	}
	if latest.InUse {
		t.Fatal("an unlocked journal must not be reported in use")
	}

	// Take the exclusive lock after the probe: this is the race window.
	held, _, err := store.Open(latest.Path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := held.Close(false); err != nil {
			t.Errorf("close held journal: %v", err)
		}
	})

	m, backend, _ := newPersistApp(t, Options{Sessions: store, Cwd: cwd, Continue: true})
	for _, msg := range execCmds(m.resumeFrom(latest.Path)) {
		m = step(t, m, msg)
	}
	if !strings.Contains(stripped(strings.Join(m.committed, "\n")), "session is open in another endmin-cli") {
		t.Fatalf("committed = %#v, want the in-use notice", m.committed)
	}
	if len(backend.starts()) != 0 {
		t.Fatalf("starts = %d, a journal locked mid-flight must not start a run", len(backend.starts()))
	}
	if m.journal != nil {
		t.Fatalf("journal = %q, want the resume to leave no journal attached", m.journal.Path())
	}
}

func TestResumeSelectorEmpty(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	m, _, _ := newPersistApp(t, Options{Sessions: store})
	m.ed.setValue("/resume")
	m = step(t, m, enterKey())
	if m.ui.topSelector() != nil {
		t.Fatal("no sessions should not open the selector")
	}
	if !strings.Contains(stripped(strings.Join(m.committed, "\n")), "no sessions") {
		t.Fatalf("committed = %#v", m.committed)
	}
}

func TestShutdownDuringTurnKeepsInterrupted(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	m, _, _ := newPersistApp(t, Options{Sessions: store})
	m.ed.setValue("long task")
	m = step(t, m, enterKey())
	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnStart}})
	path := m.journal.Path()
	m.shutdown()
	if m.journal != nil {
		t.Fatal("shutdown should close the journal")
	}
	log := waitForLog(t, path, func(log settings.SessionLog) bool {
		return log.Interrupted && log.Clean
	})
	if !log.Interrupted {
		t.Fatal("a shutdown mid-turn should stay interrupted")
	}
	if !log.Clean {
		t.Fatal("shutdown writes a close record")
	}
}

func TestResumeInUseKeepsCurrentSession(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	cwd := t.TempDir()
	m, backend, run := newPersistApp(t, Options{Sessions: store, Cwd: cwd})
	m.ed.setValue("current task")
	m = step(t, m, enterKey())
	if m.journal == nil || m.run == nil {
		t.Fatal("expected an active session")
	}
	current, currentPath := m.journal, m.journal.Path()
	other, err := store.Create(cwd, nil, "busy elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	otherPath := other.Path()
	if err := other.Close(true); err != nil {
		t.Fatal(err)
	}
	held, _, err := store.Open(otherPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := held.Close(false); err != nil {
			t.Errorf("close held journal: %v", err)
		}
	})

	m.ed.setValue("/resume")
	m = step(t, m, enterKey())
	if m.ui.topSelector() == nil {
		t.Fatal("expected the resume selector")
	}
	index := -1
	for i, item := range m.ui.topSelector().Visible() {
		if item.ID == otherPath {
			index = i
		}
	}
	if index < 0 {
		t.Fatalf("items = %#v, want %q", m.ui.topSelector().Visible(), otherPath)
	}
	m.ui.topSelector().SetCursor(index)
	m = step(t, m, enterKey())

	if !strings.Contains(stripped(strings.Join(m.committed, "\n")), "session is open in another endmin-cli") {
		t.Fatalf("committed = %#v", m.committed)
	}
	if m.run != run {
		t.Fatal("the current run must stay attached")
	}
	if m.journal != current || m.journal.Path() != currentPath {
		t.Fatalf("journal = %v, want %q", m.journal, currentPath)
	}
	run.mu.Lock()
	closes := run.closeCalls
	run.mu.Unlock()
	if closes != 0 {
		t.Fatalf("close calls = %d, want 0", closes)
	}
	if starts := backend.starts(); len(starts) != 1 {
		t.Fatalf("starts = %#v, want only the original run", starts)
	}
}

func TestNestedTurnsKeepJournalInterrupted(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	m, _, _ := newPersistApp(t, Options{Sessions: store})
	m.ed.setValue("nested turns")
	m = step(t, m, enterKey())
	path := m.journal.Path()
	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnStart}})
	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnStart}})
	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnEnd}})
	appendSentinel(t, m, sentinelText+"-1")
	if log := waitSentinel(t, path, sentinelText+"-1"); !log.Interrupted {
		t.Fatal("the outer turn is still running")
	}
	m = step(t, m, eventMsg{ev: core.Event{Type: eventTurnEnd}})
	appendSentinel(t, m, sentinelText+"-2")
	if log := waitSentinel(t, path, sentinelText+"-2"); log.Interrupted {
		t.Fatal("the last turn end should clear the interrupt")
	}
}

func TestResumePromptWaitsForPicker(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	cwd := t.TempDir()
	journal, err := store.Create(cwd, nil, "earlier prompt")
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}

	m, backend, run := newPersistApp(t, Options{Sessions: store, Cwd: cwd, Resume: true, Prompt: "do it now"})
	m = drain(t, m, m.Init())
	if m.ui.topSelector() == nil || m.ui.topSelector().ID() != dialogResume {
		t.Fatal("the picker should stay open")
	}
	if len(backend.starts()) != 0 {
		t.Fatal("no run should start before the pick")
	}
	m = step(t, m, enterKey())
	starts := backend.starts()
	if len(starts) != 1 || starts[0].Resume == nil {
		t.Fatalf("starts = %#v, want a resumed run", starts)
	}
	_, follows, _, _, _ := run.recorded()
	if len(follows) != 1 || follows[0] != "do it now" {
		t.Fatalf("follows = %#v, want the stashed prompt", follows)
	}
	if committed := stripped(strings.Join(m.committed, "\n")); strings.Contains(committed, "do it now") {
		t.Fatalf("committed = %q, want no local line before delivery", committed)
	}
	m = step(t, m, eventMsg{ev: core.Event{
		Type: eventUserMessage,
		Data: map[string]any{"text": "do it now", "kind": "followUp"},
	}})
	if committed := stripped(strings.Join(m.committed, "\n")); strings.Count(committed, "do it now") != 1 {
		t.Fatalf("committed = %q, want one delivered resume prompt", committed)
	}
}

func TestResumePromptSubmitsWhenPickerCancelled(t *testing.T) {
	store := &settings.SessionStore{Dir: t.TempDir()}
	cwd := t.TempDir()
	journal, err := store.Create(cwd, nil, "earlier prompt")
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}

	m, backend, _ := newPersistApp(t, Options{Sessions: store, Cwd: cwd, Resume: true, Prompt: "fresh start"})
	m = drain(t, m, m.Init())
	if m.ui.topSelector() == nil || m.ui.topSelector().ID() != dialogResume {
		t.Fatal("the picker should stay open")
	}
	m = step(t, m, escKey())
	if m.ui.topSelector() != nil {
		t.Fatal("escape should close the picker")
	}
	starts := backend.starts()
	if len(starts) != 1 {
		t.Fatalf("starts = %#v, want the prompt to start a run", starts)
	}
	if starts[0].Resume != nil || starts[0].Text != "fresh start" {
		t.Fatalf("task = %#v, want a fresh run", starts[0])
	}
}

func TestSessionInfoCommand(t *testing.T) {
	m, _, _ := newPersistApp(t, Options{})
	m.ed.setValue("/session")
	m = step(t, m, enterKey())
	if !strings.Contains(stripped(strings.Join(m.committed, "\n")), "not saved yet") {
		t.Fatalf("committed = %#v", m.committed)
	}

	store := &settings.SessionStore{Dir: t.TempDir()}
	m, _, _ = newPersistApp(t, Options{Sessions: store})
	m.ed.setValue("hello")
	m = step(t, m, enterKey())
	id := m.journal.ID()
	path := m.journal.Path()
	m.ed.setValue("/session")
	m = step(t, m, enterKey())
	text := strings.ReplaceAll(stripped(strings.Join(m.committed, "\n")), "\n   ", "")
	for _, want := range []string{"session " + id, path, "run: run-1 stage 1", "agent session: sess-1"} {
		if !strings.Contains(text, want) {
			t.Fatalf("committed = %q, want %q", text, want)
		}
	}
}

func TestJournalCreateFailureNotices(t *testing.T) {
	dir := t.TempDir()
	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := &settings.SessionStore{Dir: blocked}
	m, backend, _ := newPersistApp(t, Options{Sessions: store})
	m.ed.setValue("hello")
	m = step(t, m, enterKey())
	if m.journal != nil {
		t.Fatal("a failing store should not journal")
	}
	if !strings.Contains(stripped(strings.Join(m.committed, "\n")), "session persistence disabled") {
		t.Fatalf("committed = %#v", m.committed)
	}
	if len(backend.starts()) != 1 {
		t.Fatal("the run should still start")
	}
}

func TestIntegrationContinueReattachesTheSession(t *testing.T) {
	agentDir := t.TempDir()
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{
		Delay:         5 * time.Millisecond,
		MessageChunks: []string{"Hi", " there"},
		KnownSessions: []string{"session-1"},
	})
	c, err := core.New(
		core.WithAgentDir(agentDir),
		core.WithStarter(starter.Starter()),
		core.WithLogger(slog.New(slog.DiscardHandler)),
		core.WithCancelGrace(500*time.Millisecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	cwd := testkit.GitRepo(t)
	store := &settings.SessionStore{Dir: filepath.Join(agentDir, "sessions")}
	options := Options{
		Backend:  CoreBackend(c),
		Cwd:      cwd,
		Home:     t.TempDir(),
		Sessions: store,
		Files: func(context.Context, string) ([]string, error) {
			return []string{"main.go"}, nil
		},
		Branch: func(string) string { return "main" },
	}

	m := New(t.Context(), options)
	m.ed.focus()
	p := newPump()
	t.Cleanup(p.stop)
	t.Cleanup(m.shutdown)

	m.ed.setValue("Ship the parser rewrite")
	m = p.update(m, enterKey())
	m = p.wait(t, m, func(model Model) bool {
		committed := stripped(strings.Join(model.committed, "\n"))
		return !model.working() && strings.Contains(committed, "Hi there")
	}, 20*time.Second)
	if m.journal == nil {
		t.Fatal("the run should be journaled")
	}
	first := m.run.Checkpoint().SessionID
	if first == "" {
		t.Fatal("the first run should have an agent session")
	}
	m.shutdown()
	starter.SetScript(testkit.Script{
		Delay:         5 * time.Millisecond,
		MessageChunks: []string{"More"},
		KnownSessions: []string{first},
	})

	resumed := New(t.Context(), options)
	resumed.opts.Continue = true
	resumed.ed.focus()
	t.Cleanup(resumed.shutdown)
	p2 := newPump()
	t.Cleanup(p2.stop)

	cmd := resumed.initialResume()
	if cmd == nil {
		t.Fatal("continue should return a command")
	}
	for _, msg := range execCmds(cmd) {
		resumed = p2.update(resumed, msg)
	}
	resumed = p2.wait(t, resumed, func(model Model) bool {
		return model.run != nil
	}, 20*time.Second)
	if got := resumed.run.Checkpoint().SessionID; got != first {
		t.Fatalf("resumed session = %q, want %q", got, first)
	}
	if runs := c.Runs(); len(runs) != 1 {
		t.Fatalf("runs = %d, want 1", len(runs))
	}
}

func TestSavedBlockModelRoundTrip(t *testing.T) {
	tr := newTestTranscript()
	block := NewAssistantItem(tr.ctx.common, tr.ctx.md, "antigravity/gemini-4-neon-high").Restore("answer")
	saved := savedFromItem(block)
	if restored := tr.restoreItem(saved); itemModel(restored) != "antigravity/gemini-4-neon-high" {
		t.Fatalf("restored model = %q", itemModel(restored))
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	var decoded savedBlock
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Model != "antigravity/gemini-4-neon-high" {
		t.Fatalf("saved model = %q", decoded.Model)
	}
	legacy := tr.restoreItem(savedBlock{Kind: kindAssistant, Text: "legacy"})
	if got := itemModel(legacy); got != "" {
		t.Fatalf("legacy model = %q, want empty", got)
	}
}

func altUpKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModAlt}
}

func altQKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt}
}

func ctrlQKey() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: 'q', Mod: tea.ModCtrl}
}

func queueEventMsg(kind string, queue core.Queue) tea.Msg {
	return eventMsg{ev: core.Event{Type: kind, Data: queue}}
}

func TestBusyFollowUpKeysWaitForUserMessage(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	m.ed.setValue("later")
	m = step(t, m, ctrlQKey())
	steers, follows, _, _, _ := run.recorded()
	if len(steers) != 0 {
		t.Fatalf("steers = %#v, want none", steers)
	}
	if len(follows) != 1 || follows[0] != "later" {
		t.Fatalf("follows = %#v, want later", follows)
	}
	if committed := stripped(strings.Join(m.committed, "\n")); strings.Contains(committed, "later") {
		t.Fatalf("committed = %q, want no line before delivery", committed)
	}
	m.ed.setValue("also later")
	m = step(t, m, altEnterKey())
	_, follows, _, _, _ = run.recorded()
	if len(follows) != 2 || follows[1] != "also later" {
		t.Fatalf("follows = %#v", follows)
	}
	if committed := stripped(strings.Join(m.committed, "\n")); strings.Contains(committed, "also later") {
		t.Fatalf("committed = %q, want no line before delivery", committed)
	}
	m = step(t, m, eventMsg{ev: core.Event{
		Type: eventUserMessage,
		Data: map[string]any{"text": "later", "kind": "followUp"},
	}})
	if committed := stripped(strings.Join(m.committed, "\n")); strings.Count(committed, "later") != 1 {
		t.Fatalf("committed = %q, want one delivered follow-up", committed)
	}
}

func TestQueueUpdateMirrorsAndRendersGroups(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	queue := core.Queue{Steering: []string{"steer one", "steer two"}, FollowUp: []string{"follow one"}}
	m = step(t, m, queueEventMsg(eventQueueUpdate, queue))
	if len(m.pending) != 3 {
		t.Fatalf("pending = %#v, want 3 items", m.pending)
	}
	view := stripped(m.View().Content)
	for _, want := range []string{"Steering", "steer one", "steer two", "Follow-up", "follow one"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view = %q, want %q", view, want)
		}
	}
	if strings.Index(view, "steer one") > strings.Index(view, "follow one") {
		t.Fatalf("view = %q, want steering before follow-up", view)
	}
	m = step(t, m, queueEventMsg(eventQueueUpdate, core.Queue{Steering: []string{}, FollowUp: []string{}}))
	if len(m.pending) != 0 {
		t.Fatalf("pending = %#v, want empty", m.pending)
	}
	view = stripped(m.View().Content)
	if strings.Contains(view, "steer one") || strings.Contains(view, "follow one") {
		t.Fatalf("view = %q, want the queue cleared", view)
	}
}

func TestDequeueRestoresQueueToEditor(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	queue := core.Queue{Steering: []string{"one", "two"}, FollowUp: []string{"three"}}
	run.setQueue(queue)
	m = step(t, m, queueEventMsg(eventQueueUpdate, queue))
	m.ed.setValue("draft")
	m = step(t, m, altUpKey())
	want := "one\n\ntwo\n\nthree\n\ndraft"
	if got := m.ed.value(); got != want {
		t.Fatalf("editor = %q, want %q", got, want)
	}
	if !m.ed.ta.Focused() {
		t.Fatal("the editor should be focused")
	}
	if run.recordedClearCalls() != 1 {
		t.Fatalf("clear calls = %d, want 1", run.recordedClearCalls())
	}
	if len(m.pending) != 0 {
		t.Fatalf("pending = %#v, want the mirror cleared", m.pending)
	}
}

func TestDequeueAltQAndEmptyQueue(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	run.setQueue(core.Queue{FollowUp: []string{"only"}})
	m = step(t, m, altQKey())
	if got := m.ed.value(); got != "only" {
		t.Fatalf("editor = %q, want only", got)
	}
	m.ed.setValue("draft")
	m = step(t, m, altUpKey())
	if got := m.ed.value(); got != "draft" {
		t.Fatalf("editor = %q, want the draft unchanged", got)
	}
}

func TestDequeueRestoresLocalPendingBeforeRunStarts(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ed.setValue("first")
	_, first := m.Update(enterKey())
	_ = execCmds(first)
	m.ed.setValue("second")
	m = step(t, m, enterKey())
	if len(m.pending) != 1 {
		t.Fatalf("pending = %#v, want the local pre-run prompt", m.pending)
	}
	m = step(t, m, altUpKey())
	if len(m.pending) != 0 {
		t.Fatalf("pending = %#v, want the local prompt restored", m.pending)
	}
	if got := m.ed.value(); got != "second" {
		t.Fatalf("editor = %q, want second", got)
	}
}

func TestQueueRestoredEventRestoresEditor(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	m.ed.setValue("draft")
	queue := core.Queue{Steering: []string{"steer"}, FollowUp: []string{"follow"}}
	m = step(t, m, queueEventMsg(eventQueueRestored, queue))
	if got := m.ed.value(); got != "steer\n\nfollow\n\ndraft" {
		t.Fatalf("editor = %q", got)
	}
}

func TestEscapeRestoresQueueThenAborts(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	queue := core.Queue{Steering: []string{"queued work"}}
	run.setQueue(queue)
	m = step(t, m, queueEventMsg(eventQueueUpdate, queue))
	m = step(t, m, escKey())
	ops := run.recordedOps()
	if len(ops) != 2 || ops[0] != "clear" || ops[1] != "abort" {
		t.Fatalf("ops = %#v, want clear then abort", ops)
	}
	_, _, _, _, aborts := run.recorded()
	if aborts != 1 {
		t.Fatalf("aborts = %d, want 1", aborts)
	}
	if got := m.ed.value(); got != "queued work" {
		t.Fatalf("editor = %q, want the restored queue", got)
	}
}
