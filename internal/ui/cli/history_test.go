package cli

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/stream"
)

type storedEvent struct {
	RunID     string    `json:"runId"`
	Type      string    `json:"type"`
	SessionID string    `json:"sessionId,omitempty"`
	Time      time.Time `json:"time"`
	Data      cbor.Raw  `json:"data,omitempty"`
	Seq       uint64    `json:"seq,omitempty"`
}

func writeStoredEvents(t *testing.T, agentDir, id string, events []storedEvent) {
	t.Helper()
	var file bytes.Buffer
	enc := cbor.NewEncoder(&file)
	for _, event := range events {
		if err := enc.Encode(event); err != nil {
			t.Fatal(err)
		}
	}
	meta, err := cbor.Marshal(map[string]string{"id": id})
	if err != nil {
		t.Fatal(err)
	}
	streams, err := stream.Open(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	run := stream.ID{Family: "runs", Key: id}
	if err := streams.Update(func(w stream.Writer) error {
		if _, err := w.Append(run, file.Bytes(), time.Time{}); err != nil {
			return err
		}
		return w.SetMeta(run, meta)
	}); err != nil {
		t.Fatal(err)
	}
	if err := streams.Close(); err != nil {
		t.Fatal(err)
	}
}

func rawString(t *testing.T, value string) cbor.Raw {
	t.Helper()
	data, err := cbor.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestHistoryEventsFilterByTypeGrepOffsetAndLimit(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeStoredEvents(t, agentDir, "run-ev", []storedEvent{
		{RunID: "run-ev", Type: "note", Time: at, Data: rawString(t, "alpha"), Seq: 1},
		{RunID: "run-ev", Type: "note", Time: at.Add(time.Second), Data: rawString(t, "bold"), Seq: 2},
		{RunID: "run-ev", Type: "note", Time: at.Add(2 * time.Second), Data: rawString(t, "beta"), Seq: 3},
		{RunID: "run-ev", Type: "turn_end", Time: at.Add(3 * time.Second), Seq: 4},
		{RunID: "run-ev", Type: "note", Time: at.Add(4 * time.Second), Data: rawString(t, "gamma"), Seq: 5},
	})
	out, err := captureWorkflowStdout(t, func() error {
		return History([]string{"events", "--agent-dir", agentDir, "--type", "note", "--grep", "a", "--offset", "1", "--limit", "1", "run-ev"})
	})
	if err != nil {
		t.Fatalf("history events: %v", err)
	}
	want := "3 2026-12-17T20:00:02Z note \"beta\"\nnext offset: 2\n"
	if out != want {
		t.Fatalf("events output = %q, want %q", out, want)
	}
}

func TestHistoryEventsTypeFlagRepeats(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeStoredEvents(t, agentDir, "run-ev", []storedEvent{
		{RunID: "run-ev", Type: "note", Time: at, Seq: 1},
		{RunID: "run-ev", Type: "turn_end", Time: at.Add(time.Second), Seq: 2},
		{RunID: "run-ev", Type: "other", Time: at.Add(2 * time.Second), Seq: 3},
	})
	out, err := captureWorkflowStdout(t, func() error {
		return History([]string{"events", "--agent-dir", agentDir, "--type", "note", "--type", "turn_end", "run-ev"})
	})
	if err != nil {
		t.Fatalf("history events: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "1 ") || !strings.HasPrefix(lines[1], "2 ") {
		t.Fatalf("events output = %q, want only events 1 and 2", out)
	}
}

func TestHistoryEventsBytesCountAndSumFlags(t *testing.T) {
	agentDir := t.TempDir()
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	writeStoredEvents(t, agentDir, "run-ev", []storedEvent{
		{RunID: "run-ev", Type: "note", Time: at, Data: rawString(t, strings.Repeat("x", 50)), Seq: 1},
		{RunID: "run-ev", Type: "note", Time: at.Add(time.Second), Data: rawString(t, strings.Repeat("x", 50)), Seq: 2},
	})
	clipped, err := captureWorkflowStdout(t, func() error {
		return History([]string{"events", "--agent-dir", agentDir, "--bytes", "10", "--limit", "1", "run-ev"})
	})
	if err != nil {
		t.Fatalf("history events --bytes: %v", err)
	}
	if want := "1 " + at.Format(time.RFC3339) + " note " + "\"" + strings.Repeat("x", 9) + "…\nnext offset: 1\n"; clipped != want {
		t.Fatalf("clipped output = %q, want %q", clipped, want)
	}
	counted, err := captureWorkflowStdout(t, func() error {
		return History([]string{"events", "--agent-dir", agentDir, "--count", "type", "--sum", "n", "run-ev"})
	})
	if err != nil {
		t.Fatalf("history events --count: %v", err)
	}
	if counted != "type\tcount\tn\nnote\t2\t0\n" {
		t.Fatalf("count output = %q, want note counted twice with n zero", counted)
	}
}

func TestHistorySessionsDefaultsToCurrentProject(t *testing.T) {
	agentDir := t.TempDir()
	project := t.TempDir()
	t.Chdir(project)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	out, err := captureWorkflowStdout(t, func() error {
		return History([]string{"sessions", "--agent-dir", agentDir})
	})
	if err != nil {
		t.Fatalf("history sessions: %v", err)
	}
	want := "No sessions in " + cwd + "; pass all for every project.\n"
	if out != want {
		t.Fatalf("sessions output = %q, want %q", out, want)
	}
	other := t.TempDir()
	out, err = captureWorkflowStdout(t, func() error {
		return History([]string{"sessions", "--agent-dir", agentDir, "--cwd", other})
	})
	if err != nil {
		t.Fatalf("history sessions --cwd: %v", err)
	}
	if want := "No sessions in " + other + "; pass all for every project.\n"; out != want {
		t.Fatalf("sessions --cwd output = %q, want %q", out, want)
	}
	out, err = captureWorkflowStdout(t, func() error {
		return History([]string{"sessions", "--all", "--agent-dir", agentDir})
	})
	if err != nil {
		t.Fatalf("history sessions --all: %v", err)
	}
	if out != "No sessions.\n" {
		t.Fatalf("sessions --all output = %q, want %q", out, "No sessions.\n")
	}
}

func TestHistoryRunsAndReadUseTheWorkflowStore(t *testing.T) {
	agentDir, _, _ := storeFixture(t)
	out, err := captureWorkflowStdout(t, func() error {
		return History([]string{"runs", "--agent-dir", agentDir})
	})
	if err != nil {
		t.Fatalf("history runs: %v", err)
	}
	if out != "run-abc123\n" {
		t.Fatalf("runs output = %q, want %q", out, "run-abc123\n")
	}
	out, err = captureWorkflowStdout(t, func() error {
		return History([]string{"read", "--agent-dir", agentDir, "runs/run-abc123/task.md"})
	})
	if err != nil {
		t.Fatalf("history read file: %v", err)
	}
	if out != "Keep retries bounded\n" {
		t.Fatalf("read file output = %q, want %q", out, "Keep retries bounded\n")
	}
	out, err = captureWorkflowStdout(t, func() error {
		return History([]string{"read", "--agent-dir", agentDir, "runs/run-abc123"})
	})
	if err != nil {
		t.Fatalf("history read directory: %v", err)
	}
	if !strings.Contains(out, "task.md\n") || !strings.Contains(out, "01_research/\n") {
		t.Fatalf("read directory output = %q, want run entries", out)
	}
	if err := History([]string{"read", "--agent-dir", agentDir, "../state.json"}); err == nil {
		t.Fatal("history read accepted a path outside runs/")
	}
}

func TestHistoryRejectsBadArguments(t *testing.T) {
	agentDir := t.TempDir()
	cases := [][]string{
		{},
		{"bogus"},
		{"sessions", "--agent-dir", agentDir, "extra"},
		{"events", "--agent-dir", agentDir},
		{"read", "--agent-dir", agentDir},
		{"runs", "--agent-dir", agentDir, "extra"},
		{"events", "--agent-dir", agentDir, "--offset", "nope", "run-ev"},
	}
	for _, args := range cases {
		if err := History(args); err == nil {
			t.Fatalf("%v must fail", args)
		}
	}
}
