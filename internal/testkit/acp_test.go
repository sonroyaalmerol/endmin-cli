package testkit

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestFakeImplementsHost(t *testing.T) {
	var host specpkg.Host = NewFakePorts(t.TempDir(), t.TempDir())
	host.Notify(specpkg.LevelInfo, "ready")
	host.SetStatus("workflow", "workflow run-abc123: Research")
	host.SetWidget("workflow-workers", []string{"line 1"})
	host.SetWidget("workflow-workers", nil)
	host.AppendEntry("workflow-worker-receipt", map[string]string{"runId": "run-abc123"})
	host.SendUserMessage("hello", specpkg.SendOpts{ExpandTemplates: true})
	host.SetActive([]string{"read", "workflow_handoff"})

	f := host.(*FakePorts)
	f.SelectFn = func(_ context.Context, _ string, options []string) (string, bool) {
		return options[0], true
	}
	got, ok := host.Select(context.Background(), "pick", []string{"a", "b"})
	if !ok || got != "a" {
		t.Fatalf("unexpected select result: %q, %v", got, ok)
	}
	if len(f.Notifies) != 1 || f.Notifies[0].Message != "ready" {
		t.Fatalf("unexpected notifies: %+v", f.Notifies)
	}
	if len(f.Widgets) != 2 || f.Widgets[1].Lines != nil {
		t.Fatalf("unexpected widgets: %+v", f.Widgets)
	}
	if entries := host.CustomEntries("workflow-worker-receipt"); len(entries) != 1 {
		t.Fatalf("expected 1 receipt entry, got %d", len(entries))
	}
	if !host.SetModel(specpkg.ModelRef{Provider: "zai", ID: "glm-5.4"}) {
		t.Fatal("expected SetModel to succeed")
	}
	if cur := host.Current(); cur == nil || cur.Key() != "zai/glm-5.4" {
		t.Fatalf("unexpected current model: %+v", cur)
	}
}

func TestFakeNewSessionAppliesSpec(t *testing.T) {
	ctx := context.Background()
	host := NewFakePorts(t.TempDir(), t.TempDir())
	host.AppendEntry("stale-note", map[string]int{"n": 0})
	var setupSession string
	var seenInSetup []string
	spec := specpkg.NewSessionSpec{
		Entries: []specpkg.Entry{
			{Type: "custom-note", Data: json.RawMessage(`{"n":1}`)},
			{Type: "custom-note", Data: json.RawMessage(`{"n":2}`)},
		},
		Setup: func(sessionID string) error {
			setupSession = sessionID
			for _, raw := range host.CustomEntries("custom-note") {
				seenInSetup = append(seenInSetup, string(raw))
			}
			return nil
		},
		Send: &specpkg.SendSpec{Text: "hello there", Opts: specpkg.SendOpts{DeliverAs: "steer"}},
	}
	cancelled, err := host.NewSession(ctx, spec)
	if err != nil || cancelled {
		t.Fatalf("NewSession = %v, %v", cancelled, err)
	}
	if setupSession != host.SessionID() || setupSession == "" {
		t.Fatalf("setup ran for %q, session is %q", setupSession, host.SessionID())
	}
	if !slices.Equal(seenInSetup, []string{"{\"n\":1}", "{\"n\":2}"}) {
		t.Fatalf("entries visible inside setup = %q", seenInSetup)
	}
	if got := host.CustomEntries("stale-note"); got != nil {
		t.Fatalf("a new session must start without the old entries: %s", got)
	}
	if len(host.Messages) != 1 || host.Messages[0] != (SentMessage{Text: "hello there", Opts: specpkg.SendOpts{DeliverAs: "steer"}}) {
		t.Fatalf("messages = %+v", host.Messages)
	}

	before := host.SessionID()
	host.NewSessionFn = func(_ context.Context, got specpkg.NewSessionSpec) (bool, error) {
		if len(got.Entries) != 0 || got.Setup != nil || got.Send != nil {
			t.Fatalf("scripted spec = %+v", got)
		}
		return true, nil
	}
	cancelled, err = host.NewSession(ctx, specpkg.NewSessionSpec{})
	if err != nil || !cancelled {
		t.Fatalf("scripted NewSession = %v, %v", cancelled, err)
	}
	if host.SessionID() != before || len(host.Messages) != 1 {
		t.Fatalf("a cancelled session must change nothing: %q %+v", host.SessionID(), host.Messages)
	}
}
