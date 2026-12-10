package agent_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/agent"
	"github.com/sonroyaalmerol/snry-agy/internal/acptest"
)

func newRuntime(t *testing.T, mutate func(*agent.Options)) (*agent.Runtime, *acptest.Fake) {
	t.Helper()
	host := acptest.NewHost()
	opts := agent.Options{Starter: host.Starter(), FileSystem: true}
	if mutate != nil {
		mutate(&opts)
	}
	rt, err := agent.New(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rt.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	fake := host.Fake()
	if fake == nil {
		t.Fatal("fake agent not started")
	}
	return rt, fake
}

func newSession(t *testing.T, rt *agent.Runtime) *agent.Session {
	t.Helper()
	session, err := rt.NewSession(context.Background(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func waitEvent(t *testing.T, sub *agent.Subscription, kind agent.EventType, timeout time.Duration) agent.Event {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case event, ok := <-sub.Events():
			if !ok {
				t.Fatalf("subscription closed while waiting for %s", kind)
			}
			if event.Type == kind {
				return event
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s", kind)
		}
	}
}

func waitState(t *testing.T, session *agent.Session, want agent.State) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for session.State() != want {
		if time.Now().After(deadline) {
			t.Fatalf("state = %s, want %s", session.State(), want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestNewSessionAppliesConfiguration(t *testing.T) {
	rt, fake := newRuntime(t, nil)
	dir := t.TempDir()
	session, err := rt.NewSession(context.Background(), agent.SessionOptions{
		Cwd:    dir,
		Mode:   "plan",
		Model:  "gemini-4-neon-low",
		Effort: "high",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessions := fake.NewSessions()
	if len(sessions) != 1 || sessions[0].Cwd != dir {
		t.Fatalf("new sessions = %+v", sessions)
	}
	if calls := fake.ModeCalls(); len(calls) != 1 || calls[0].ModeID != "plan" {
		t.Fatalf("mode calls = %+v", calls)
	}
	configIDs := map[string]bool{}
	for _, call := range fake.ConfigCalls() {
		configIDs[call.ConfigID] = true
	}
	if !configIDs["model"] || !configIDs["thought_level"] {
		t.Fatalf("config calls = %+v", fake.ConfigCalls())
	}
	if session.Mode() != "plan" || session.Model() != "gemini-4-neon-low" || session.Effort() != "high" {
		t.Fatalf("session config = %s %s %s", session.Mode(), session.Model(), session.Effort())
	}
	if session.Models() == nil || len(session.Models().AvailableModels) == 0 {
		t.Fatal("models not exposed")
	}
	if session.Modes() == nil || len(session.Modes().AvailableModes) == 0 {
		t.Fatal("modes not exposed")
	}
	if len(session.ConfigOptions()) == 0 {
		t.Fatal("config options not exposed")
	}
	caps := fake.InitializeParams().ClientCapabilities
	if caps.FS == nil || !caps.FS.ReadTextFile || !caps.FS.WriteTextFile {
		t.Fatalf("capabilities = %+v", caps)
	}
	if caps.Terminal {
		t.Fatal("terminal capability must stay false")
	}
}

func TestFileSystemCapabilityCanBeDisabled(t *testing.T) {
	_, fake := newRuntime(t, func(o *agent.Options) { o.FileSystem = false })
	caps := fake.InitializeParams().ClientCapabilities
	if caps.FS == nil || caps.FS.ReadTextFile || caps.FS.WriteTextFile {
		t.Fatalf("capabilities = %+v", caps)
	}
}

func TestModelFallsBackToSetModel(t *testing.T) {
	rt, fake := newRuntime(t, nil)
	fake.SetRejectConfigs("model")
	session, err := rt.NewSession(context.Background(), agent.SessionOptions{Cwd: t.TempDir(), Model: "gemini-4-neon-low"})
	if err != nil {
		t.Fatal(err)
	}
	calls := fake.ModelCalls()
	if len(calls) != 1 || calls[0].ModelID != "gemini-4-neon-low" {
		t.Fatalf("model calls = %+v", calls)
	}
	if session.Model() != "gemini-4-neon-low" {
		t.Fatalf("model = %q", session.Model())
	}
}

func TestPromptStreamsEventsAndTracksText(t *testing.T) {
	rt, fake := newRuntime(t, nil)
	session := newSession(t, rt)
	fake.SetScript(acptest.Script{
		MessageChunks: []string{"hel", "lo"},
		ThoughtChunks: []string{"thinking"},
		ToolCalls:     []acp.ToolCall{{ToolCallID: "tc1", Kind: acp.ToolKindRead, Title: "read"}},
		PlanEntries:   []acp.PlanEntry{{Content: "step"}},
	})
	sub := rt.Subscribe()
	t.Cleanup(func() { sub.Unsubscribe() })
	stop, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("hi")})
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop reason = %q", stop)
	}
	if session.LastAssistantText() != "hello" {
		t.Fatalf("assistant text = %q", session.LastAssistantText())
	}
	if session.State() != agent.StateIdle {
		t.Fatalf("state = %s", session.State())
	}
	prompts := fake.Prompts()
	if len(prompts) != 1 || len(prompts[0].Prompt) != 1 || prompts[0].Prompt[0].Text != "hi" {
		t.Fatalf("prompts = %+v", prompts)
	}
	var kinds []agent.EventType
	eventsTimer := time.NewTimer(2 * time.Second)
	defer eventsTimer.Stop()
	for len(kinds) < 7 {
		select {
		case event := <-sub.Events():
			kinds = append(kinds, event.Type)
		case <-eventsTimer.C:
			t.Fatalf("events = %v", kinds)
		}
	}
	want := []agent.EventType{
		agent.EventTurnStart,
		agent.EventMessageChunk,
		agent.EventMessageChunk,
		agent.EventThoughtChunk,
		agent.EventToolCall,
		agent.EventPlan,
		agent.EventTurnEnd,
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("events = %v, want %v", kinds, want)
		}
	}
}

func TestPromptReturnsBusyWhenRunning(t *testing.T) {
	rt, fake := newRuntime(t, nil)
	session := newSession(t, rt)
	fake.SetScript(acptest.Script{Delay: 200 * time.Millisecond})
	errs := make(chan error, 1)
	go func() {
		_, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("long")})
		errs <- err
	}()
	waitState(t, session, agent.StateRunning)
	_, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("again")})
	if !errors.Is(err, agent.ErrBusy) {
		t.Fatalf("error = %v", err)
	}
	if err := <-errs; err != nil {
		t.Fatal(err)
	}
}

func TestQuotaErrorRecorded(t *testing.T) {
	rt, fake := newRuntime(t, nil)
	session := newSession(t, rt)
	fake.SetScript(acptest.Script{MessageChunks: []string{"\nRESOURCE_EXHAUSTED (code 429): Individual quota reached.\n"}})
	sub := rt.Subscribe()
	t.Cleanup(func() { sub.Unsubscribe() })
	stop, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("hi")})
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop reason = %q", stop)
	}
	if session.ErrorMessage() == "" {
		t.Fatal("quota failure not recorded")
	}
	event := waitEvent(t, sub, agent.EventTurnEnd, time.Second)
	end, ok := event.Data.(agent.TurnEnd)
	if !ok || end.ErrorMessage == "" {
		t.Fatalf("turn end = %+v", event.Data)
	}
}

func TestUnknownSession(t *testing.T) {
	rt, _ := newRuntime(t, nil)
	if _, err := rt.Session("missing"); !errors.Is(err, agent.ErrNotFound) {
		t.Fatalf("error = %v", err)
	}
}

func TestCloseReleasesSession(t *testing.T) {
	rt, fake := newRuntime(t, nil)
	session := newSession(t, rt)
	if err := session.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if session.State() != agent.StateClosed {
		t.Fatalf("state = %s", session.State())
	}
	if _, err := rt.Session(session.ID()); !errors.Is(err, agent.ErrNotFound) {
		t.Fatalf("error = %v", err)
	}
	if !fake.HasCall(acp.MethodSessionClose) {
		t.Fatal("session/close not sent")
	}
}
