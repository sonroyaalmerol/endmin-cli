package portstest

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports"
)

func TestFakeImplementsHost(t *testing.T) {
	var host ports.Host = New(t.TempDir(), t.TempDir())
	host.UI().Notify(ports.LevelInfo, "ready")
	host.UI().SetStatus("mwp", "MWP run-abc123: Research")
	host.UI().SetWidget("mwp-workers", []string{"line 1"})
	host.UI().SetWidget("mwp-workers", nil)
	host.Session().AppendEntry("mwp-worker-receipt", map[string]string{"runId": "run-abc123"})
	host.Session().SendUserMessage("hello", ports.SendOpts{ExpandTemplates: true})
	host.Tools().SetActive([]string{"read", "mwp_handoff"})

	f := host.(*Fake)
	f.SelectFn = func(_ context.Context, _ string, options []string) (string, bool) {
		return options[0], true
	}
	got, ok := host.UI().Select(context.Background(), "pick", []string{"a", "b"})
	if !ok || got != "a" {
		t.Fatalf("unexpected select result: %q, %v", got, ok)
	}
	if len(f.Notifies) != 1 || f.Notifies[0].Message != "ready" {
		t.Fatalf("unexpected notifies: %+v", f.Notifies)
	}
	if len(f.Widgets) != 2 || f.Widgets[1].Lines != nil {
		t.Fatalf("unexpected widgets: %+v", f.Widgets)
	}
	if entries := host.Session().CustomEntries("mwp-worker-receipt"); len(entries) != 1 {
		t.Fatalf("expected 1 receipt entry, got %d", len(entries))
	}
	if !host.Models().SetModel(ports.ModelRef{Provider: "zai", ID: "glm-5.4"}) {
		t.Fatal("expected SetModel to succeed")
	}
	if cur := host.Models().Current(); cur == nil || cur.Key() != "zai/glm-5.4" {
		t.Fatalf("unexpected current model: %+v", cur)
	}
}

func TestFakeNewSessionAppliesSpec(t *testing.T) {
	ctx := context.Background()
	host := New(t.TempDir(), t.TempDir())
	host.AppendEntry("stale-note", map[string]int{"n": 0})
	var setupSession string
	var seenInSetup []string
	spec := ports.NewSessionSpec{
		Entries: []ports.Entry{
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
		Send: &ports.SendSpec{Text: "hello there", Opts: ports.SendOpts{DeliverAs: "steer"}},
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
	if len(host.Messages) != 1 || host.Messages[0] != (SentMessage{Text: "hello there", Opts: ports.SendOpts{DeliverAs: "steer"}}) {
		t.Fatalf("messages = %+v", host.Messages)
	}

	before := host.SessionID()
	host.NewSessionFn = func(_ context.Context, got ports.NewSessionSpec) (bool, error) {
		if len(got.Entries) != 0 || got.Setup != nil || got.Send != nil {
			t.Fatalf("scripted spec = %+v", got)
		}
		return true, nil
	}
	cancelled, err = host.NewSession(ctx, ports.NewSessionSpec{})
	if err != nil || !cancelled {
		t.Fatalf("scripted NewSession = %v, %v", cancelled, err)
	}
	if host.SessionID() != before || len(host.Messages) != 1 {
		t.Fatalf("a cancelled session must change nothing: %q %+v", host.SessionID(), host.Messages)
	}
}
