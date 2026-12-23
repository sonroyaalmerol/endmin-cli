package history

import (
	"context"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

func writeSession(t *testing.T, agentDir, id, cwd, title string, updated time.Time, live bool, events []runs.Event) string {
	t.Helper()
	log, err := runs.OpenLog(agentDir, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	var h runs.History
	h.StartLog(log)
	bus := pubsub.New[runs.Event](0)
	for _, event := range events {
		if event.Time.IsZero() {
			event.Time = updated
		}
		h.Publish(event, bus, true)
	}
	if err := log.Close(&h, live); err != nil {
		t.Fatal(err)
	}
	dir, err := runs.RunDir(agentDir, id)
	if err != nil {
		t.Fatal(err)
	}
	meta := runs.Meta{ID: id, Info: runs.RunInfo{Cwd: cwd, Started: updated}, Title: title, Live: live, Updated: updated}
	data, err := cbor.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, runs.MetaFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeWorkflowStore(t *testing.T, agentDir string) {
	t.Helper()
	store, err := workflow.Open(agentDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	files := []struct {
		name string
		body string
	}{
		{"runs/run-w1abcd/state.json", `{"stage":1}`},
		{"runs/run-w1abcd/task.md", "Fix the bug\n"},
		{"runs/run-w1abcd/03_plan/output/plan.md", "- step one\n"},
		{"runs/run-w2abcd/task.md", "Other\n"},
	}
	for _, file := range files {
		if err := store.WriteFile(filepath.Join(store.Workspace(), filepath.FromSlash(file.name)), []byte(file.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSessionsAreNewestFirstByIDWithinTheCurrentProject(t *testing.T) {
	agentDir := t.TempDir()
	cwd := t.TempDir()
	other := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-b", cwd, "Second", at, true, nil)
	writeSession(t, agentDir, "run-a", cwd, "First", at, false, nil)
	writeSession(t, agentDir, "run-c", cwd, "Earlier", at.Add(-time.Hour), true, nil)
	writeSession(t, agentDir, "run-z", other, "Elsewhere", at.Add(time.Hour), true, nil)

	text, err := Render(agentDir, Query{Action: "sessions", Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("sessions output has %d lines:\n%s", len(lines), text)
	}
	if lines[0] != "id\tupdated\tlive\tcwd\ttitle" {
		t.Fatalf("header = %q", lines[0])
	}
	want := []string{
		"run-a\t2026-12-17T20:00:00Z\tfalse\t" + cwd + "\tFirst",
		"run-b\t2026-12-17T20:00:00Z\ttrue\t" + cwd + "\tSecond",
		"run-c\t2026-12-17T19:00:00Z\ttrue\t" + cwd + "\tEarlier",
	}
	for i, line := range want {
		if lines[i+1] != line {
			t.Fatalf("line %d = %q, want %q", i+1, lines[i+1], line)
		}
	}

	all, err := Render(agentDir, Query{Action: "sessions", Cwd: cwd, All: true})
	if err != nil {
		t.Fatal(err)
	}
	first := strings.Split(strings.TrimSuffix(all, "\n"), "\n")[1]
	if !strings.HasPrefix(first, "run-z\t") {
		t.Fatalf("all sessions start with %q, want run-z", first)
	}
}

func TestSessionsWithoutAMatchingProjectExplainsAll(t *testing.T) {
	agentDir := t.TempDir()
	cwd := t.TempDir()
	other := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-z", other, "Elsewhere", at, true, nil)
	text, err := Render(agentDir, Query{Action: "sessions", Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "pass all") || strings.Contains(text, "run-z") {
		t.Fatalf("sessions output = %q, want a hint to pass all", text)
	}
}

type eventNote struct {
	Text string `cbor:"text" json:"text"`
	N    int    `cbor:"n" json:"n"`
}

func TestEventsShowSeqTimeTypeAndCompactData(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "user_message", Time: at, Data: eventNote{Text: "hello", N: 1}},
		{Type: "turn_end", Time: at.Add(time.Second)},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev"})
	if err != nil {
		t.Fatal(err)
	}
	want := "1 2026-12-17T20:00:00Z user_message {\"n\":1,\"text\":\"hello\"}\n" +
		"2 2026-12-17T20:00:01Z turn_end\n"
	if text != want {
		t.Fatalf("events output = %q, want %q", text, want)
	}
}

func TestEventsRenderToolCallRawInputAsReadableJSON(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "tool_call", Time: at, Data: acp.ToolCallUpdate{
			ToolCallID: "call-1",
			Name:       "bash",
			RawInput:   json.RawMessage(`{"command":"rm -rf /tmp/example && echo x > out"}`),
		}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, `"rawInput":{"command":"rm -rf /tmp/example && echo x > out"}`) {
		t.Fatalf("tool call input is unreadable:\n%s", text)
	}
	grepped, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Grep: "rm -rf /tmp/example && echo x > out"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(grepped, "1 ") || strings.Contains(strings.TrimSuffix(grepped, "\n"), "\n") {
		t.Fatalf("grep on a tool call input = %q, want only event 1", grepped)
	}
}

func TestEventsRenderNullDataWithoutPanicking(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	var missing *eventNote
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: missing},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev"})
	if err != nil {
		t.Fatal(err)
	}
	want := "1 2026-12-17T20:00:00Z note null\n"
	if text != want {
		t.Fatalf("events output = %q, want %q", text, want)
	}
}

type vault struct {
	secret string
}

func (v vault) Ask(context.Context, string, string) error { return nil }
func (v vault) Value(string) (string, bool)               { return "", false }
func (v vault) Forget(string)                             {}
func (v vault) Redact(text string) string                 { return strings.ReplaceAll(text, v.secret, "<redacted>") }

func TestEventsRedactKnownSecretsBeforeClipping(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	secret := strings.Repeat("z", 40)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: strings.Repeat("a", eventDataBytes-15) + secret},
	})
	tool := Tool(adapter.Deps{AgentDir: agentDir, Vault: vault{secret: secret}})
	result, err := tool.Run(context.Background(), json.RawMessage(`{"action":"events","session":"run-ev"}`), func(string) {})
	if err != nil || result.IsError {
		t.Fatalf("events = %q, %v", result.Text, err)
	}
	if !strings.Contains(result.Text, "<redacted>") {
		t.Fatalf("events output = %q, want the redacted text inside the clipped data", result.Text)
	}
	if strings.Contains(result.Text, "zzzz") {
		t.Fatalf("events output = %q, leaks the secret prefix across the clip", result.Text)
	}
}

func TestEventsFilterByTypeAndGrep(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "user_message", Time: at, Data: "hello world"},
		{Type: "note", Time: at.Add(time.Second), Data: "first note"},
		{Type: "note", Time: at.Add(2 * time.Second), Data: "second note"},
		{Type: "turn_end", Time: at.Add(3 * time.Second)},
	})
	typed, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Types: []string{"note"}})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(typed, "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "2 ") || !strings.HasPrefix(lines[1], "3 ") {
		t.Fatalf("note events = %q", typed)
	}
	grepped, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Grep: "second"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(grepped, "3 ") || strings.Contains(strings.TrimSuffix(grepped, "\n"), "\n") {
		t.Fatalf("grep output = %q, want only event 3", grepped)
	}
	none, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Grep: "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if none != "No events match." {
		t.Fatalf("no match output = %q", none)
	}
	bad, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Grep: "("})
	if err == nil {
		t.Fatalf("bad regexp succeeded with %q", bad)
	}
}

func TestEventsPageWithOffsetAndLimitAndPrintNextOffset(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	var events []runs.Event
	for i := range 4 {
		events = append(events, runs.Event{Type: "note", Time: at.Add(time.Duration(i) * time.Second), Data: i})
	}
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, events)

	page, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Limit: 1, Offset: 1})
	if err != nil {
		t.Fatal(err)
	}
	want := "2 2026-12-17T20:00:01Z note 1\nnext offset: 2\n"
	if page != want {
		t.Fatalf("page = %q, want %q", page, want)
	}
	last, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Limit: 1, Offset: 3})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(last, "4 ") || strings.Contains(last, "next offset") {
		t.Fatalf("last page = %q, want event 4 and no next offset", last)
	}
	past, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Offset: 9})
	if err != nil {
		t.Fatal(err)
	}
	if past != "No events at offset 9." {
		t.Fatalf("past end = %q", past)
	}
}

func TestEventsDefaultLimitIsOneHundred(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	events := make([]runs.Event, defaultEventLimit+2)
	for i := range events {
		events[i] = runs.Event{Type: "note", Time: at.Add(time.Duration(i) * time.Second), Data: i}
	}
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, events)
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev"})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) != defaultEventLimit+1 {
		t.Fatalf("default limit returned %d lines, want %d plus next offset", len(lines), defaultEventLimit)
	}
	if lines[len(lines)-1] != "next offset: 100" {
		t.Fatalf("trailer = %q", lines[len(lines)-1])
	}
}

func TestEventsClipLongDataToAboutTwoHundredBytes(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	long := strings.Repeat("x", 300)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: long},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev"})
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(text)
	if len(fields) != 4 {
		t.Fatalf("event line = %q, want seq time type data", text)
	}
	if !strings.HasSuffix(fields[3], "…") || len(fields[3]) > eventDataBytes+len("…") {
		t.Fatalf("clipped data has %d bytes and suffix %q, want at most %d plus ellipsis", len(fields[3]), fields[3], eventDataBytes)
	}
}

func TestEventsMissingSessionIsAnError(t *testing.T) {
	agentDir := t.TempDir()
	if _, err := Render(agentDir, Query{Action: "events", Session: "run-nope"}); err == nil {
		t.Fatal("events on a missing session succeeded")
	}
	if _, err := Render(agentDir, Query{Action: "events"}); err == nil {
		t.Fatal("events without a session succeeded")
	}
}

func TestWorkflowRunsAreListedAndRead(t *testing.T) {
	agentDir := t.TempDir()
	writeWorkflowStore(t, agentDir)
	runsText, err := Render(agentDir, Query{Action: "runs"})
	if err != nil {
		t.Fatal(err)
	}
	if runsText != "run-w1abcd\nrun-w2abcd\n" {
		t.Fatalf("runs = %q", runsText)
	}
	fileText, err := Render(agentDir, Query{Action: "read", Path: "runs/run-w1abcd/state.json"})
	if err != nil {
		t.Fatal(err)
	}
	if fileText != `{"stage":1}` {
		t.Fatalf("read file = %q", fileText)
	}
	dirText, err := Render(agentDir, Query{Action: "read", Path: "runs/run-w1abcd"})
	if err != nil {
		t.Fatal(err)
	}
	if dirText != "03_plan/\nstate.json\ntask.md\n" {
		t.Fatalf("read dir = %q", dirText)
	}
	store, err := workflow.OpenReadOnly(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	workspace := store.Workspace()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	absolute, err := Render(agentDir, Query{Action: "read", Path: filepath.Join(workspace, "runs", "run-w1abcd", "state.json")})
	if err != nil {
		t.Fatal(err)
	}
	if absolute != `{"stage":1}` {
		t.Fatalf("absolute read = %q", absolute)
	}
}

func TestReadRejectsPathsOutsideARun(t *testing.T) {
	agentDir := t.TempDir()
	writeWorkflowStore(t, agentDir)
	outside := filepath.Join(t.TempDir(), "state.json")
	for _, raw := range []string{"", "state.json", "runs", "../state.json", "runs/../state.json", "runs/run-w1abcd/../../state.json", "/etc/passwd", outside} {
		if text, err := Render(agentDir, Query{Action: "read", Path: raw}); err == nil {
			t.Errorf("read %q succeeded with %q, want an error", raw, text)
		}
	}
	if _, err := Render(agentDir, Query{Action: "read", Path: "runs/run-w1abcd/missing.txt"}); err == nil {
		t.Error("read of a missing file succeeded")
	}
}

func TestAbsentWorkflowStoreReturnsNothingAndCreatesNothing(t *testing.T) {
	agentDir := t.TempDir()
	for _, q := range []Query{{Action: "runs"}, {Action: "read", Path: "runs/run-w1abcd/state.json"}} {
		text, err := Render(agentDir, q)
		if err != nil || text != "" {
			t.Fatalf("Render(%s) = %q, %v, want nothing", q.Action, text, err)
		}
	}
	entries, err := os.ReadDir(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("Render created %v", entries)
	}
}

type fileState struct {
	mode fs.FileMode
	body string
}

func snapshotDir(t *testing.T, root string) map[string]fileState {
	t.Helper()
	out := map[string]fileState{}
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		body, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		out[rel] = fileState{mode: info.Mode().Perm(), body: string(body)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRenderLeavesTheAgentDirectoryByteIdentical(t *testing.T) {
	agentDir := t.TempDir()
	cwd := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	dir := writeSession(t, agentDir, "run-packed", cwd, "Packed", at, false, []runs.Event{
		{Type: "user_message", Time: at, Data: "hello"},
	})
	if _, err := runs.TidyKeptRuns(agentDir, at.Add(25*time.Hour), 0, nil); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	packed := false
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".gz") {
			packed = true
		}
	}
	if !packed {
		t.Fatalf("the session events were not packed: %v", entries)
	}
	writeWorkflowStore(t, agentDir)
	before := snapshotDir(t, agentDir)
	queries := []Query{
		{Action: "sessions", Cwd: cwd},
		{Action: "events", Session: "run-packed"},
		{Action: "runs"},
		{Action: "read", Path: "runs/run-w1abcd/state.json"},
		{Action: "read", Path: "runs/run-w1abcd"},
	}
	for _, q := range queries {
		first, err := Render(agentDir, q)
		if err != nil {
			t.Fatalf("%s: %v", q.Action, err)
		}
		second, err := Render(agentDir, q)
		if err != nil {
			t.Fatalf("%s again: %v", q.Action, err)
		}
		if first != second {
			t.Fatalf("%s output changed between runs:\n%q\n%q", q.Action, first, second)
		}
		if first == "" {
			t.Fatalf("%s returned nothing", q.Action)
		}
	}
	after := snapshotDir(t, agentDir)
	if !maps.Equal(before, after) {
		t.Fatalf("the agent directory changed:\nbefore: %v\nafter: %v", before, after)
	}
}

func TestLendingOffersTheHistoryToolWithoutAHost(t *testing.T) {
	lending := Lending()
	tool := lending.Tool(adapter.Deps{})
	if tool.Spec.Name != Name {
		t.Fatalf("tool name = %q, want %q", tool.Spec.Name, Name)
	}
	if !strings.Contains(lending.Prompt.String(), "`"+Name+"` tool") {
		t.Fatalf("prompt does not name the tool:\n%s", lending.Prompt)
	}
}

func TestToolRunsWithoutAHandlerHost(t *testing.T) {
	agentDir := t.TempDir()
	other := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-there", other, "There", at, true, nil)
	tool := Tool(adapter.Deps{AgentDir: agentDir})
	result, err := tool.Run(context.Background(), json.RawMessage(`{"action":"sessions","all":true}`), func(string) {})
	if err != nil || result.IsError {
		t.Fatalf("sessions with all = %q, %v", result.Text, err)
	}
	if !strings.Contains(result.Text, "run-there") {
		t.Fatalf("sessions with all = %q, want run-there", result.Text)
	}
	result, err = tool.Run(context.Background(), json.RawMessage(`{"action":"sessions"}`), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(result.Text, "current project") {
		t.Fatalf("sessions without a host = %q, want an error naming the current project", result.Text)
	}
	result, err = tool.Run(context.Background(), json.RawMessage(`{"action":"events","session":"run-missing"}`), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("missing session returned %q, want an error", result.Text)
	}
	result, err = tool.Run(context.Background(), json.RawMessage(`{"action":"nope"}`), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(result.Text, "unknown action") {
		t.Fatalf("unknown action returned %q, want an error", result.Text)
	}
}

func TestRenderRejectsUnknownOrIncompleteQueries(t *testing.T) {
	agentDir := t.TempDir()
	if _, err := Render(agentDir, Query{}); err == nil {
		t.Fatal("Render with no action succeeded")
	}
	if _, err := Render(agentDir, Query{Action: "nope"}); err == nil {
		t.Fatal("Render with an unknown action succeeded")
	}
	if _, err := Render(agentDir, Query{Action: "sessions"}); err == nil {
		t.Fatal("sessions without a cwd succeeded")
	}
}
