package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/stream"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

func writeSession(t testing.TB, agentDir, id, cwd, title string, updated time.Time, live bool, events []runs.Event) {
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
	meta := runs.Meta{ID: id, Info: runs.RunInfo{Cwd: cwd, Started: updated}, Title: title, Live: live, Updated: updated}
	data, err := cbor.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	streams, err := stream.Open(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := streams.Update(func(w stream.Writer) error {
		return w.SetMeta(stream.ID{Family: "runs", Key: id}, data)
	}); err != nil {
		t.Fatal(err)
	}
	if err := streams.Close(); err != nil {
		t.Fatal(err)
	}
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

type usageMeta struct {
	Model        string  `cbor:"model" json:"model"`
	PromptTokens int     `cbor:"promptTokens" json:"promptTokens"`
	Cost         float64 `cbor:"cost" json:"cost,omitempty"`
}

type usageNote struct {
	Meta usageMeta `cbor:"meta" json:"meta"`
}

type whoNote struct {
	Who string `cbor:"who" json:"who"`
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

func embeddedJSONEvent(t testing.TB, at time.Time, text string) runs.Event {
	t.Helper()
	raw, err := cbor.Marshal([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return runs.Event{Type: "tool_call", Time: at, Data: cbor.Raw(raw)}
}

func TestEventsRenderEmbeddedJSONWithDuplicateNamesAndKeepsTheData(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		embeddedJSONEvent(t, at, `{"command":"first","command":"second"}`),
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, `{"command":"first","command":"second"}`) {
		t.Fatalf("events output = %q, want the duplicate-name JSON kept", text)
	}
	counted, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "command"})
	if err != nil {
		t.Fatal(err)
	}
	if counted != "command\tcount\nsecond\t1\n" {
		t.Fatalf("count by command = %q, want the event counted under its last command", counted)
	}
}

func TestEventsRenderEmbeddedJSONWithInvalidUTF8AndKeepsTheData(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		embeddedJSONEvent(t, at, "{\"command\":\"bad\xffbyte\"}"),
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Grep: "bad"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(text, "1 ") {
		t.Fatalf("grep on invalid UTF-8 JSON = %q, want event 1 matched", text)
	}
}

func TestEventsRenderEmbeddedJSONKeepsKeysInTheirWrittenOrder(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		embeddedJSONEvent(t, at, `{"zeta":1,"alpha":2,"mid":3}`),
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, `{"zeta":1,"alpha":2,"mid":3}`) {
		t.Fatalf("events output = %q, want the keys in the order they were written", text)
	}
}

func TestEventsGrepCannotMatchAnEscapedSecret(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	secret := `ab"cd\ef` + strings.Repeat("z", 40)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: whoNote{Who: "user " + secret}},
	})
	tool := Tool(adapter.Deps{AgentDir: agentDir, Vault: vault{secret: secret}})
	result, err := tool.Run(context.Background(), json.RawMessage(`{"action":"events","session":"run-ev","grep":"zzzz"}`), func(string) {})
	if err != nil || result.IsError {
		t.Fatalf("grep = %q, %v", result.Text, err)
	}
	if result.Text != "No events match." {
		t.Fatalf("grep matched the redacted secret: %q", result.Text)
	}
}

func TestEventsListingRedactsNumericSecrets(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	secret := "1234567890123456789"
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: json.RawMessage(`{"who":` + secret + `}`)},
	})
	tool := Tool(adapter.Deps{AgentDir: agentDir, Vault: vault{secret: secret}})
	result, err := tool.Run(context.Background(), json.RawMessage(`{"action":"events","session":"run-ev"}`), func(string) {})
	if err != nil || result.IsError {
		t.Fatalf("events = %q, %v", result.Text, err)
	}
	if strings.Contains(result.Text, secret) {
		t.Fatalf("events output leaks a numeric secret: %q", result.Text)
	}
	if !strings.Contains(result.Text, `{"who":<redacted>}`) {
		t.Fatalf("events output = %q, want the numeric value redacted", result.Text)
	}
}

func TestEventsListingFailsOnAValueThatCannotBeConverted(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: map[string]float64{"n": math.NaN()}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev"})
	var eventErr *eventError
	if !errors.As(err, &eventErr) || eventErr.seq != 1 || eventErr.eventType != "note" {
		t.Fatalf("listing a NaN value = %q, error %v, want an event error for event 1 note", text, err)
	}
	if !strings.Contains(err.Error(), "event 1 note") {
		t.Fatalf("listing a NaN value error = %q, want the message to name event 1 note", err)
	}
}

func TestEventsGrepFailsOnAValueThatCannotBeConverted(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: map[string]float64{"n": math.NaN()}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Grep: "note"})
	var eventErr *eventError
	if !errors.As(err, &eventErr) || eventErr.seq != 1 || eventErr.eventType != "note" {
		t.Fatalf("grep over a NaN value = %q, error %v, want an event error for event 1 note", text, err)
	}
	if !strings.Contains(err.Error(), "event 1 note") {
		t.Fatalf("grep over a NaN value error = %q, want the message to name event 1 note", err)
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

func TestEventsRenderCBORTimeTagAsRFC3339(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: map[string]cbor.Tag{"when": {Number: 1, Content: at.Unix()}}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"when":"2026-12-17T20:00:00Z"}`; !strings.Contains(text, want) {
		t.Fatalf("events output = %q, want the time tag rendered as %s", text, want)
	}
}

func TestEventsRenderCBORBignumAsDecimal(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: map[string]cbor.Tag{"n": {Number: 2, Content: []byte{1, 0, 0, 0, 0, 0, 0, 0, 0}}}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"n":18446744073709551616}`; !strings.Contains(text, want) {
		t.Fatalf("events output = %q, want the bignum printed as %s", text, want)
	}
}

func TestEventsRenderInvalidUTF8StringWithReplacementCharacter(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: "bad\xffbyte"},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "\"bad\uFFFDbyte\""; !strings.Contains(text, want) {
		t.Fatalf("events output = %q, want the invalid byte shown as %s", text, want)
	}
}

func TestEventsGrepMatchesTheRedactedText(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	secret := strings.Repeat("z", 40)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: whoNote{Who: "user " + secret}},
	})
	tool := Tool(adapter.Deps{AgentDir: agentDir, Vault: vault{secret: secret}})
	result, err := tool.Run(context.Background(), json.RawMessage(`{"action":"events","session":"run-ev","grep":"user <redacted>"}`), func(string) {})
	if err != nil || result.IsError {
		t.Fatalf("grep = %q, %v", result.Text, err)
	}
	if !strings.HasPrefix(result.Text, "1 ") {
		t.Fatalf("grep for the redacted text = %q, want event 1", result.Text)
	}
}

func TestEventsCountReportsAFailedValueInsteadOfLosingIt(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: map[string]float64{"n": math.NaN()}},
		{Type: "note", Time: at.Add(time.Second), Data: map[string]float64{"n": 1}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "n"})
	var eventErr *eventError
	if !errors.As(err, &eventErr) || eventErr.seq != 1 || eventErr.eventType != "note" {
		t.Fatalf("count over a NaN value = %q, error %v, want an event error for event 1 note", text, err)
	}
	if !strings.Contains(err.Error(), "event 1 note") {
		t.Fatalf("count over a NaN value error = %q, want the message to name event 1 note", err)
	}
}

func TestEventsCountReportsANaNSumValueAsAnEventError(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: map[string]float64{"n": math.NaN()}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "type", Sum: []string{"n"}})
	var eventErr *eventError
	if !errors.As(err, &eventErr) || eventErr.seq != 1 || eventErr.eventType != "note" {
		t.Fatalf("count sum over a NaN value = %q, error %v, want an event error for event 1 note", text, err)
	}
}

func TestEventsCountGrepReportsANaNValueAsAnEventError(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: map[string]float64{"n": math.NaN()}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "type", Grep: "note"})
	var eventErr *eventError
	if !errors.As(err, &eventErr) || eventErr.seq != 1 || eventErr.eventType != "note" {
		t.Fatalf("count with grep over a NaN value = %q, error %v, want an event error for event 1 note", text, err)
	}
}

func TestEventsCountFailsOnASumThatCannotBeConverted(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		embeddedJSONEvent(t, at, `{"model":"a","tokens":1e400}`),
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "model", Sum: []string{"tokens"}})
	var eventErr *eventError
	if !errors.As(err, &eventErr) || eventErr.seq != 1 || eventErr.eventType != "tool_call" {
		t.Fatalf("count sum over 1e400 = %q, error %v, want an event error for event 1 tool_call", text, err)
	}
	if !strings.Contains(err.Error(), "event 1 tool_call") {
		t.Fatalf("count sum over 1e400 error = %q, want the message to name event 1 tool_call", err)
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

func TestEventsBytesCapClipsDataToTheRequestedSize(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: strings.Repeat("x", eventDataBytes+100)},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Bytes: 20})
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(text)
	if len(fields) != 4 {
		t.Fatalf("event line = %q, want seq time type data", text)
	}
	if len(fields[3]) != 20+len("…") || !strings.HasSuffix(fields[3], "…") {
		t.Fatalf("data has %d bytes, want %d clipped bytes plus an ellipsis", len(fields[3]), 20)
	}
	whole, err := Render(agentDir, Query{Action: "events", Session: "run-ev"})
	if err != nil {
		t.Fatal(err)
	}
	defaultFields := strings.Fields(whole)
	if len(defaultFields) != 4 || len(defaultFields[3]) != eventDataBytes+len("…") {
		t.Fatalf("default data has %d bytes, want %d clipped bytes plus an ellipsis", len(defaultFields[3]), eventDataBytes)
	}
}

func TestEventsCountGroupsByType(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at},
		{Type: "note", Time: at.Add(time.Second)},
		{Type: "note", Time: at.Add(2 * time.Second)},
		{Type: "turn_end", Time: at.Add(3 * time.Second)},
		{Type: "user_message", Time: at.Add(4 * time.Second)},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "type"})
	if err != nil {
		t.Fatal(err)
	}
	want := "type\tcount\nnote\t3\nturn_end\t1\nuser_message\t1\n"
	if text != want {
		t.Fatalf("count by type = %q, want %q", text, want)
	}
	filtered, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "type", Types: []string{"note", "turn_end"}})
	if err != nil {
		t.Fatal(err)
	}
	wantFiltered := "type\tcount\nnote\t3\nturn_end\t1\n"
	if filtered != wantFiltered {
		t.Fatalf("filtered count by type = %q, want %q", filtered, wantFiltered)
	}
}

func TestEventsCountGroupsByDataFieldAndCountsMissingAsNone(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "user_message", Time: at, Data: eventNote{Text: "alpha"}},
		{Type: "user_message", Time: at.Add(time.Second), Data: eventNote{Text: "beta"}},
		{Type: "user_message", Time: at.Add(2 * time.Second), Data: eventNote{Text: "alpha"}},
		{Type: "turn_end", Time: at.Add(3 * time.Second)},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "text"})
	if err != nil {
		t.Fatal(err)
	}
	want := "text\tcount\nalpha\t2\n(none)\t1\nbeta\t1\n"
	if text != want {
		t.Fatalf("count by text = %q, want %q", text, want)
	}
	grepped, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "text", Grep: "beta"})
	if err != nil {
		t.Fatal(err)
	}
	if grepped != "text\tcount\nbeta\t1\n" {
		t.Fatalf("grepped count by text = %q, want only beta", grepped)
	}
}

func TestEventsCountSumsNumericFieldsAndSkipsNonNumericValues(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "usage", Time: at, Data: usageNote{Meta: usageMeta{Model: "a", PromptTokens: 10, Cost: 0.5}}},
		{Type: "usage", Time: at.Add(time.Second), Data: usageNote{Meta: usageMeta{Model: "a", PromptTokens: 20}}},
		{Type: "usage", Time: at.Add(2 * time.Second), Data: usageNote{Meta: usageMeta{Model: "b", PromptTokens: 5, Cost: 1.25}}},
		{Type: "note", Time: at.Add(3 * time.Second), Data: eventNote{Text: "not a number"}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "meta.model", Sum: []string{"meta.promptTokens", "meta.cost"}})
	if err != nil {
		t.Fatal(err)
	}
	want := "meta.model\tcount\tmeta.promptTokens\tmeta.cost\n" +
		"a\t2\t30\t0.5\n" +
		"(none)\t1\t0\t0\n" +
		"b\t1\t5\t1.25\n"
	if text != want {
		t.Fatalf("count with sums = %q, want %q", text, want)
	}
}

func TestEventsCountRedactsSecretsInGroupKeys(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	secret := strings.Repeat("z", 40)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: whoNote{Who: "user " + secret}},
		{Type: "note", Time: at.Add(time.Second), Data: whoNote{Who: "user " + secret}},
	})
	tool := Tool(adapter.Deps{AgentDir: agentDir, Vault: vault{secret: secret}})
	result, err := tool.Run(context.Background(), json.RawMessage(`{"action":"events","session":"run-ev","count":"who"}`), func(string) {})
	if err != nil || result.IsError {
		t.Fatalf("count = %q, %v", result.Text, err)
	}
	if strings.Contains(result.Text, "zzzz") {
		t.Fatalf("count output leaks the secret: %q", result.Text)
	}
	if !strings.Contains(result.Text, "user <redacted>\t2") {
		t.Fatalf("count output = %q, want the redacted key counted twice", result.Text)
	}
}

func benchUsageSession(b *testing.B) string {
	b.Helper()
	agentDir := b.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	events := make([]runs.Event, 1000)
	for i := range events {
		events[i] = runs.Event{
			Type: "usage",
			Time: at.Add(time.Duration(i) * time.Second),
			Data: usageNote{Meta: usageMeta{Model: "m" + string(rune('a'+i%5)), PromptTokens: i, Cost: 0.5}},
		}
	}
	writeSession(b, agentDir, "run-bench", b.TempDir(), "", at, false, events)
	return agentDir
}

func BenchmarkRenderEventsList(b *testing.B) {
	agentDir := benchUsageSession(b)
	query := Query{Action: "events", Session: "run-bench"}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := Render(agentDir, query); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRenderEventCount(b *testing.B) {
	agentDir := benchUsageSession(b)
	query := Query{Action: "events", Session: "run-bench", Count: "meta.model", Sum: []string{"meta.promptTokens", "meta.cost"}}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := Render(agentDir, query); err != nil {
			b.Fatal(err)
		}
	}
}

func benchEmbeddedJSONSession(b *testing.B) string {
	b.Helper()
	agentDir := b.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	events := make([]runs.Event, 1000)
	for i := range events {
		text := fmt.Sprintf(`{"model":"m%d","meta":{"promptTokens":%d,"cost":0.5}}`, i%5, i)
		events[i] = embeddedJSONEvent(b, at.Add(time.Duration(i)*time.Second), text)
	}
	writeSession(b, agentDir, "run-bench", b.TempDir(), "", at, false, events)
	return agentDir
}

func BenchmarkRenderEventCountEmbeddedJSON(b *testing.B) {
	agentDir := benchEmbeddedJSONSession(b)
	query := Query{Action: "events", Session: "run-bench", Count: "model", Sum: []string{"meta.promptTokens", "meta.cost"}}
	counted, err := Render(agentDir, query)
	if err != nil {
		b.Fatal(err)
	}
	if !strings.Contains(counted, "m1\t200\t") {
		b.Fatalf("embedded JSON count = %q, want the m1 group of 200 events", counted)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := Render(agentDir, query); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRenderEventsListEmbeddedJSON(b *testing.B) {
	agentDir := benchEmbeddedJSONSession(b)
	query := Query{Action: "events", Session: "run-bench"}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := Render(agentDir, query); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRenderEventCountGrep(b *testing.B) {
	agentDir := benchUsageSession(b)
	query := Query{Action: "events", Session: "run-bench", Grep: `"model":"mc"`, Count: "meta.model", Sum: []string{"meta.promptTokens", "meta.cost"}}
	filtered, err := Render(agentDir, query)
	if err != nil {
		b.Fatal(err)
	}
	if !strings.Contains(filtered, "mc\t200\t99900\t100\n") {
		b.Fatalf("grepped count = %q, want the mc group of 200 events", filtered)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := Render(agentDir, query); err != nil {
			b.Fatal(err)
		}
	}
}

func TestEventsCountRedactsAllDigitNumericSecretsInSums(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	secret := "1234567890123456789"
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: json.RawMessage(`{"who":` + secret + `}`)},
	})
	tool := Tool(adapter.Deps{AgentDir: agentDir, Vault: vault{secret: secret}})
	result, err := tool.Run(context.Background(), json.RawMessage(`{"action":"events","session":"run-ev","count":"type","sum":["who"]}`), func(string) {})
	if err != nil || result.IsError {
		t.Fatalf("count = %q, %v", result.Text, err)
	}
	if strings.Contains(result.Text, secret) {
		t.Fatalf("count output leaks an all-digit numeric secret in a sum: %q", result.Text)
	}
	if !strings.Contains(result.Text, "note\t1\t<redacted>\n") {
		t.Fatalf("count output = %q, want the redacted sum", result.Text)
	}
}

func TestEventsCountReadsFieldsThroughCBORTags(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "usage", Time: at, Data: map[string]cbor.Tag{"meta": {Number: 100, Content: map[string]string{"model": "a"}}}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "meta.model"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "meta.model\tcount\na\t1\n"; text != want {
		t.Fatalf("count through a CBOR tag = %q, want %q", text, want)
	}
}

func TestEventsGrepNullDoesNotMatchEventsWithoutData(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at},
	})
	listed, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Grep: "null"})
	if err != nil {
		t.Fatal(err)
	}
	if listed != "No events match." {
		t.Fatalf("listing grep null = %q, want no match for an event without data", listed)
	}
	counted, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Grep: "null", Count: "type"})
	if err != nil {
		t.Fatal(err)
	}
	if counted != "No events match." {
		t.Fatalf("count grep null = %q, want no match for an event without data", counted)
	}
}

func TestEventsFailOnDataThatCannotDecodeIntoJSONValues(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: map[int]string{1: "a"}},
	})
	for name, query := range map[string]Query{
		"listing": {Action: "events", Session: "run-ev"},
		"grep":    {Action: "events", Session: "run-ev", Grep: "note"},
		"count":   {Action: "events", Session: "run-ev", Count: "meta.model"},
	} {
		_, err := Render(agentDir, query)
		var eventErr *eventError
		if !errors.As(err, &eventErr) || eventErr.seq != 1 || eventErr.eventType != "note" {
			t.Fatalf("%s over data with integer map keys: error = %v, want an event error for event 1 note", name, err)
		}
		if !strings.Contains(err.Error(), "event 1 note") {
			t.Fatalf("%s error = %q, want the message to name event 1 note", name, err)
		}
	}
}

func TestEventsCountSumsFieldsInsideEmbeddedJSON(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		embeddedJSONEvent(t, at, `{"model":"a","tokens":3}`),
		embeddedJSONEvent(t, at.Add(time.Second), `{"model":"a","tokens":4}`),
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "model", Sum: []string{"tokens"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "model\tcount\ttokens\na\t2\t7\n"; text != want {
		t.Fatalf("count over embedded JSON = %q, want %q", text, want)
	}
}

type blobModelNote struct {
	Meta blobModelMeta `cbor:"meta" json:"meta"`
}

type blobModelMeta struct {
	Model []byte `cbor:"model" json:"model"`
}

func TestEventsCountGroupsByNestedEmbeddedJSONLeaf(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "usage", Time: at, Data: blobModelNote{Meta: blobModelMeta{Model: []byte(`"a"`)}}},
		{Type: "usage", Time: at.Add(time.Second), Data: blobModelNote{Meta: blobModelMeta{Model: []byte(`"a"`)}}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "meta.model"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "meta.model\tcount\na\t2\n"; text != want {
		t.Fatalf("count over a nested JSON leaf = %q, want %q", text, want)
	}
}

func TestEventsCountGroupsByNestedPlainTextLeaf(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "usage", Time: at, Data: blobModelNote{Meta: blobModelMeta{Model: []byte("plain-a")}}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "meta.model"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "meta.model\tcount\nplain-a\t1\n"; text != want {
		t.Fatalf("count over a nested plain text leaf = %q, want %q", text, want)
	}
}

func TestEventDataDecodesEmbeddedJSONOnceAcrossFieldReads(t *testing.T) {
	raw, err := cbor.Marshal(blobModelNote{Meta: blobModelMeta{Model: []byte(`{"name":"a"}`)}})
	if err != nil {
		t.Fatal(err)
	}
	const reads = 10
	datas := make([]eventData, reads+1)
	for i := range datas {
		data, err := newEventData(runs.Event{Type: "usage", Data: cbor.Raw(raw)})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok, err := data.field([]string{"meta"}); err != nil || !ok {
			t.Fatalf("field meta = ok %v, error %v, want the object", ok, err)
		}
		datas[i] = data
	}
	next := 0
	var readErr error
	allocs := testing.AllocsPerRun(reads, func() {
		data := &datas[next]
		next++
		found, ok, err := data.field([]string{"meta", "model", "name"})
		if err != nil || !ok || found.text != "a" {
			readErr = fmt.Errorf("field meta.model.name = %q, ok %v, error %v, want \"a\"", found.text, ok, err)
		}
	})
	if readErr != nil {
		t.Fatal(readErr)
	}
	if allocs != 0 {
		t.Fatalf("field read of meta.model.name after reading meta allocates %v times per read, want 0 from the cached embedded JSON", allocs)
	}
}

func TestEventsCountRedactsKeysThatJsonEscapes(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	secret := `ab"cd\ef` + strings.Repeat("z", 40)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: whoNote{Who: "user " + secret}},
		{Type: "note", Time: at.Add(time.Second), Data: whoNote{Who: "user " + secret}},
	})
	tool := Tool(adapter.Deps{AgentDir: agentDir, Vault: vault{secret: secret}})
	result, err := tool.Run(context.Background(), json.RawMessage(`{"action":"events","session":"run-ev","count":"who"}`), func(string) {})
	if err != nil || result.IsError {
		t.Fatalf("count = %q, %v", result.Text, err)
	}
	if strings.Contains(result.Text, "zzzz") || strings.Contains(result.Text, `\"`) {
		t.Fatalf("count output leaks the escaped secret: %q", result.Text)
	}
	if !strings.Contains(result.Text, "user <redacted>\t2") {
		t.Fatalf("count output = %q, want the redacted key counted twice", result.Text)
	}
}

func TestEventsCountRedactsSecretsInObjectKeys(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	secret := strings.Repeat("z", 40)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: map[string]map[string]int{"who": {secret: 1}}},
	})
	tool := Tool(adapter.Deps{AgentDir: agentDir, Vault: vault{secret: secret}})
	result, err := tool.Run(context.Background(), json.RawMessage(`{"action":"events","session":"run-ev","count":"who"}`), func(string) {})
	if err != nil || result.IsError {
		t.Fatalf("count = %q, %v", result.Text, err)
	}
	if strings.Contains(result.Text, "zzzz") {
		t.Fatalf("count output leaks a secret used as an object key: %q", result.Text)
	}
	if !strings.Contains(result.Text, `"<redacted>":1`) {
		t.Fatalf("count output = %q, want the object key redacted", result.Text)
	}
}

func TestEventsCountRedactsAllDigitNumericSecrets(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	secret := "1234567890123456789"
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: json.RawMessage(`{"who":` + secret + `}`)},
		{Type: "note", Time: at.Add(time.Second), Data: json.RawMessage(`{"who":` + secret + `}`)},
	})
	tool := Tool(adapter.Deps{AgentDir: agentDir, Vault: vault{secret: secret}})
	result, err := tool.Run(context.Background(), json.RawMessage(`{"action":"events","session":"run-ev","count":"who"}`), func(string) {})
	if err != nil || result.IsError {
		t.Fatalf("count = %q, %v", result.Text, err)
	}
	if strings.Contains(result.Text, secret) {
		t.Fatalf("count output leaks an all-digit numeric secret: %q", result.Text)
	}
	if !strings.Contains(result.Text, "<redacted>\t2") {
		t.Fatalf("count output = %q, want the redacted numeric key counted twice", result.Text)
	}
}

func TestEventsListingRedactsSecretsThatJsonEscapes(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	secret := "ab\"cd\\ef" + strings.Repeat("z", 40)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: whoNote{Who: "user " + secret}},
	})
	tool := Tool(adapter.Deps{AgentDir: agentDir, Vault: vault{secret: secret}})
	result, err := tool.Run(context.Background(), json.RawMessage(`{"action":"events","session":"run-ev"}`), func(string) {})
	if err != nil || result.IsError {
		t.Fatalf("events = %q, %v", result.Text, err)
	}
	if strings.Contains(result.Text, "zzzz") || strings.Contains(result.Text, `\"`) {
		t.Fatalf("events output leaks the escaped secret: %q", result.Text)
	}
	if !strings.Contains(result.Text, "user <redacted>") {
		t.Fatalf("events output = %q, want the redacted text", result.Text)
	}
}

func TestEventsCountKeepsLongKeysSharingAPrefixApart(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	prefix := strings.Repeat("p", countKeyBytes+20)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "usage", Time: at, Data: usageNote{Meta: usageMeta{Model: prefix + "a", PromptTokens: 1}}},
		{Type: "usage", Time: at.Add(time.Second), Data: usageNote{Meta: usageMeta{Model: prefix + "b", PromptTokens: 2}}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "meta.model", Sum: []string{"meta.promptTokens"}})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("count by a long key = %q, want a header and two rows", text)
	}
	for i, wantTokens := range []string{"1", "2"} {
		fields := strings.Split(lines[i+1], "\t")
		if len(fields) != 3 || fields[1] != "1" || fields[2] != wantTokens {
			t.Fatalf("row %d = %q, want a single event summing %s", i, fields, wantTokens)
		}
		if len(fields[0]) != countKeyBytes+len("…") {
			t.Fatalf("row %d key has %d bytes, want it clipped when printed to %d", i, len(fields[0]), countKeyBytes)
		}
	}
}

func TestEventsCountPrintsKeysOnOneLine(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: eventNote{Text: "first line\nsecond\tcolumn"}},
		{Type: "note", Time: at.Add(time.Second), Data: eventNote{Text: "first line\nsecond\tcolumn"}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "text"})
	if err != nil {
		t.Fatal(err)
	}
	want := "text\tcount\nfirst line second column\t2\n"
	if text != want {
		t.Fatalf("count by a multi-line key = %q, want %q", text, want)
	}
}

type bigNote struct {
	A int64 `cbor:"a" json:"a"`
	B int64 `cbor:"b" json:"b"`
}

func TestEventsCountSumOfLargeIntegersDoesNotWrap(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: bigNote{A: math.MaxInt64, B: -1}},
		{Type: "note", Time: at.Add(time.Second), Data: bigNote{A: math.MaxInt64, B: -1}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "type", Sum: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	want := "type\tcount\ta\tb\nnote\t2\t18446744073709552000\t-2\n"
	if text != want {
		t.Fatalf("count sums = %q, want %q", text, want)
	}
}

func TestEventsCountSumOfNegativeLargeIntegersDoesNotWrap(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: bigNote{A: math.MinInt64, B: 1}},
		{Type: "note", Time: at.Add(time.Second), Data: bigNote{A: math.MinInt64, B: 1}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "type", Sum: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	want := "type\tcount\ta\tb\nnote\t2\t-18446744073709552000\t2\n"
	if text != want {
		t.Fatalf("count sums = %q, want %q", text, want)
	}
}

func TestEventsCountSumLandingOnInt64BoundariesStaysInteger(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: bigNote{A: math.MaxInt64 - 1, B: math.MinInt64 + 1}},
		{Type: "note", Time: at.Add(time.Second), Data: bigNote{A: 1, B: -1}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "type", Sum: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	want := "type\tcount\ta\tb\nnote\t2\t9223372036854775807\t-9223372036854775808\n"
	if text != want {
		t.Fatalf("count sums = %q, want %q", text, want)
	}
}

type mixedUsageMeta struct {
	Model        string `cbor:"model" json:"model"`
	PromptTokens string `cbor:"promptTokens" json:"promptTokens"`
	Cost         bool   `cbor:"cost" json:"cost"`
}

type mixedUsageNote struct {
	Meta mixedUsageMeta `cbor:"meta" json:"meta"`
}

func TestEventsCountSkipsStringValuesOfSummedFields(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "usage", Time: at, Data: usageNote{Meta: usageMeta{Model: "a", PromptTokens: 10}}},
		{Type: "usage", Time: at.Add(time.Second), Data: mixedUsageNote{Meta: mixedUsageMeta{Model: "a", PromptTokens: "5", Cost: true}}},
	})
	text, err := Render(agentDir, Query{Action: "events", Session: "run-ev", Count: "meta.model", Sum: []string{"meta.promptTokens", "meta.cost"}})
	if err != nil {
		t.Fatal(err)
	}
	want := "meta.model\tcount\tmeta.promptTokens\tmeta.cost\na\t2\t10\t0\n"
	if text != want {
		t.Fatalf("count sums = %q, want %q", text, want)
	}
}

func TestEventsCountRejectsSumWithoutCountAndPaging(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeSession(t, agentDir, "run-ev", t.TempDir(), "", at, false, []runs.Event{
		{Type: "note", Time: at, Data: eventNote{Text: "hello"}},
	})
	for _, query := range []Query{
		{Action: "events", Session: "run-ev", Sum: []string{"n"}},
		{Action: "events", Session: "run-ev", Count: "type", Offset: 1},
		{Action: "events", Session: "run-ev", Count: "type", Limit: 5},
		{Action: "events", Session: "run-ev", Count: "type", Sum: []string{" "}},
	} {
		if text, err := Render(agentDir, query); err == nil {
			t.Errorf("Render(%+v) = %q, want an error", query, text)
		}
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
	writeSession(t, agentDir, "run-packed", cwd, "Packed", at, false, []runs.Event{
		{Type: "user_message", Time: at, Data: "hello"},
	})
	if _, err := runs.TidyKeptRuns(agentDir, at.Add(25*time.Hour), 0, nil); err != nil {
		t.Fatal(err)
	}
	packed, err := filepath.Glob(filepath.Join(agentDir, "storage", "streams", "segments", "*.zst"))
	if err != nil || len(packed) == 0 {
		t.Fatalf("segments = %v, %v; want the session events packed before the snapshot", packed, err)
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
	if !strings.Contains(tool.Spec.Prompt.String(), "`"+Name+"` tool") {
		t.Fatalf("prompt does not name the tool:\n%s", tool.Spec.Prompt)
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
