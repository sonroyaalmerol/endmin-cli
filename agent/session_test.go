package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func newRuntime(t *testing.T, mutate func(*agent.Options)) (*agent.Runtime, *testkit.FakeACP) {
	t.Helper()
	host := testkit.NewACPHost()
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
	if configIDs["model"] {
		t.Fatalf("a suffixed model must not use set_config_option: %+v", fake.ConfigCalls())
	}
	if !configIDs["thought_level"] {
		t.Fatalf("config calls = %+v", fake.ConfigCalls())
	}
	if calls := fake.ModelCalls(); len(calls) != 1 || calls[0].ModelID != "gemini-4-neon-low" {
		t.Fatalf("model calls = %+v", calls)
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

func TestModelUsesConfigOptionForBaseID(t *testing.T) {
	rt, fake := newRuntime(t, nil)
	session, err := rt.NewSession(context.Background(), agent.SessionOptions{Cwd: t.TempDir(), Model: "gemini-4-neon"})
	if err != nil {
		t.Fatal(err)
	}
	if calls := fake.ModelCalls(); len(calls) != 0 {
		t.Fatalf("a base model must not use set_model: %+v", calls)
	}
	seen := false
	for _, call := range fake.ConfigCalls() {
		if call.ConfigID == "model" && call.Value == "gemini-4-neon" {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("config calls = %+v", fake.ConfigCalls())
	}
	if session.Model() != "gemini-4-neon" {
		t.Fatalf("model = %q", session.Model())
	}
}

func TestModelFallsBackToSetModel(t *testing.T) {
	rt, fake := newRuntime(t, nil)
	fake.SetRejectConfigs("model")
	session, err := rt.NewSession(context.Background(), agent.SessionOptions{Cwd: t.TempDir(), Model: "gemini-unknown"})
	if err != nil {
		t.Fatal(err)
	}
	calls := fake.ModelCalls()
	if len(calls) != 1 || calls[0].ModelID != "gemini-unknown" {
		t.Fatalf("model calls = %+v", calls)
	}
	if session.Model() != "gemini-unknown" {
		t.Fatalf("model = %q", session.Model())
	}
}

func TestNewSessionSendsSystemPromptMeta(t *testing.T) {
	rt, fake := newRuntime(t, nil)
	if _, err := rt.NewSession(context.Background(), agent.SessionOptions{Cwd: t.TempDir(), SystemPrompt: "be brief"}); err != nil {
		t.Fatal(err)
	}
	sessions := fake.NewSessions()
	if len(sessions) != 1 {
		t.Fatalf("new sessions = %+v", sessions)
	}
	meta := sessions[0].Meta
	if meta == nil || meta.Antigravity == nil || meta.Antigravity.SystemPrompt == nil || meta.Antigravity.SystemPrompt.Append != "be brief" {
		t.Fatalf("meta = %+v", meta)
	}
	data, err := json.Marshal(sessions[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"_meta":{"antigravity":{"systemPrompt":{"append":"be brief"}}}`) {
		t.Fatalf("json = %s", data)
	}
	if _, err := rt.NewSession(context.Background(), agent.SessionOptions{Cwd: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	sessions = fake.NewSessions()
	if sessions[1].Meta != nil {
		t.Fatalf("meta = %+v", sessions[1].Meta)
	}
}

func TestAgentProfileArgsAreForwarded(t *testing.T) {
	var gotArgs []string
	host := testkit.NewACPHost()
	starter := func(ctx context.Context, _ acp.Config, args []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		gotArgs = append([]string(nil), args...)
		return host.Starter()(ctx, acp.Config{}, args)
	}
	dir := t.TempDir()
	rt, err := agent.New(t.Context(), agent.Options{
		Starter:   starter,
		Agent:     "endmin",
		GeminiDir: filepath.Join(dir, "gemini"),
		LogFile:   filepath.Join(dir, "logs", "acp-run.log"),
	})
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
	want := "acp --agent endmin --gemini-dir " + filepath.Join(dir, "gemini") + " --log-file " + filepath.Join(dir, "logs", "acp-run.log")
	if strings.Join(gotArgs, " ") != want {
		t.Fatalf("args = %q, want %q", strings.Join(gotArgs, " "), want)
	}
}

func TestPromptStreamsEventsAndTracksText(t *testing.T) {
	rt, fake := newRuntime(t, nil)
	session := newSession(t, rt)
	fake.SetScript(testkit.Script{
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
	fake.SetScript(testkit.Script{Delay: 200 * time.Millisecond})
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
	fake.SetScript(testkit.Script{MessageChunks: []string{"\nRESOURCE_EXHAUSTED (code 429): Individual quota reached.\n"}})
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

func TestResumeSessionKeepsID(t *testing.T) {
	rt, fake := newRuntime(t, nil)
	dir := t.TempDir()
	created := newSession(t, rt)
	fake.SetScript(testkit.Script{MessageChunks: []string{"continued"}})
	resumed, err := rt.NewSession(context.Background(), agent.SessionOptions{Cwd: dir, ResumeID: created.ID()})
	if err != nil {
		t.Fatal(err)
	}
	if resumed.ID() != created.ID() {
		t.Fatalf("resumed id = %q, want %q", resumed.ID(), created.ID())
	}
	if resumed.Cwd() != dir {
		t.Fatalf("resumed cwd = %q, want %q", resumed.Cwd(), dir)
	}
	if len(fake.Resumes()) != 1 || fake.Resumes()[0].SessionID != created.ID() {
		t.Fatalf("resumes = %+v", fake.Resumes())
	}
	if len(fake.NewSessions()) != 1 {
		t.Fatalf("resume must not create a new session: %+v", fake.NewSessions())
	}
	if _, err := resumed.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("again")}); err != nil {
		t.Fatal(err)
	}
	if resumed.LastAssistantText() != "continued" {
		t.Fatalf("assistant text = %q", resumed.LastAssistantText())
	}
}

func TestResumeSessionUnsupported(t *testing.T) {
	host := testkit.NewACPHost()
	host.DisableResume()
	rt, err := agent.New(t.Context(), agent.Options{Starter: host.Starter(), FileSystem: true})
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
	session, err := rt.NewSession(context.Background(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.NewSession(context.Background(), agent.SessionOptions{Cwd: t.TempDir(), ResumeID: session.ID()}); !errors.Is(err, agent.ErrResumeUnsupported) {
		t.Fatalf("resume = %v, want ErrResumeUnsupported", err)
	}
}

func TestResumeUnknownSessionFails(t *testing.T) {
	rt, _ := newRuntime(t, nil)
	if _, err := rt.NewSession(context.Background(), agent.SessionOptions{Cwd: t.TempDir(), ResumeID: "session-missing"}); err == nil {
		t.Fatal("resuming an unknown session must fail")
	}
}
