package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"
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

func TestSessionIDsAreUniqueAcrossAgents(t *testing.T) {
	handler := &fakeMCP{tools: testTools(), hook: func(context.Context, string, json.RawMessage) (llm.MCPResult, error) {
		return llm.MCPResult{Text: "ok"}, nil
	}}
	first := apiagentNewRuntime(t, agent.APIOptions{Client: &fakeCompleter{}}, handler)
	second := apiagentNewRuntime(t, agent.APIOptions{Client: &fakeCompleter{}}, handler)
	firstSession, err := first.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	secondSession, err := second.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if firstSession.ID() == secondSession.ID() {
		t.Fatalf("two agents issued the same session id %q", firstSession.ID())
	}
	next, err := first.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if next.ID() == firstSession.ID() {
		t.Fatalf("one agent reused session id %q", firstSession.ID())
	}
	for _, id := range []string{firstSession.ID(), secondSession.ID(), next.ID()} {
		if !strings.HasPrefix(id, "api-") {
			t.Fatalf("session id %q lost its prefix", id)
		}
	}
}

func TestPromptPullsSteeringAfterToolRound(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: "read", Arguments: `{}`}},
				FinishReason: "tool_calls",
			}, nil
		}
		return llm.ChatResponse{Content: "finished", FinishReason: "stop"}, nil
	}}
	handler := &fakeMCP{tools: testTools()}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, handler)
	var mu sync.Mutex
	var sessions []string
	rt.SetSteeringSource(func(sessionID string) []string {
		mu.Lock()
		defer mu.Unlock()
		sessions = append(sessions, sessionID)
		if len(sessions) == 1 {
			return []string{"steer A"}
		}
		return nil
	})
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("do it")})
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn", stop)
	}
	requests := comp.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	second := requests[1]
	toolIndex, steerIndex := -1, -1
	for i, message := range second.Messages {
		if message.Role == "tool" {
			toolIndex = i
		}
		if message.Role == "user" && message.Content == "steer A" {
			steerIndex = i
		}
	}
	if toolIndex < 0 || steerIndex < 0 || steerIndex <= toolIndex {
		t.Fatalf("second messages = %+v", second.Messages)
	}
	mu.Lock()
	if len(sessions) != 1 || sessions[0] != session.ID() {
		t.Fatalf("steering sessions = %q, want [%s]", sessions, session.ID())
	}
	mu.Unlock()
	var chunkFound bool
	for _, event := range drain(sub) {
		if event.Type != agent.EventSessionUpdate {
			continue
		}
		data, ok := event.Data.(agent.SessionUpdateData)
		if ok && data.Kind == acp.UpdateUserMessageChunk {
			chunkFound = true
		}
	}
	if !chunkFound {
		t.Fatal("no user_message_chunk update emitted")
	}
}

type steeringNotFoundHandler struct {
	acp.ClientHandlers
	mu    sync.Mutex
	calls int
}

func (h *steeringNotFoundHandler) TakeSteering(context.Context, acp.TakeSteeringParams) (acp.TakeSteeringResult, error) {
	h.mu.Lock()
	h.calls++
	h.mu.Unlock()
	return acp.TakeSteeringResult{}, &acp.RPCError{Code: acp.CodeMethodNotFound, Message: "steering unsupported"}
}

func (h *steeringNotFoundHandler) Calls() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls
}

func TestPromptStopsPullingSteeringWhenMethodNotFound(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n <= 2 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: fmt.Sprintf("call-%d", n), Name: "read", Arguments: `{}`}},
				FinishReason: "tool_calls",
			}, nil
		}
		return llm.ChatResponse{Content: "finished", FinishReason: "stop"}, nil
	}}
	handler := &steeringNotFoundHandler{}
	opts := agent.APIOptions{
		Client:  comp,
		Models:  []string{"openai/gpt-5"},
		Default: "openai/gpt-5",
		Dial:    pipeDial(&fakeMCP{tools: testTools()}),
	}
	proc, err := acp.Spawn(t.Context(), acp.Config{Starter: agent.APIStarter(opts), Handler: handler})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := proc.Close(ctx); err != nil {
			t.Errorf("close process: %v", err)
		}
	})
	ctx := t.Context()
	if _, err := proc.Agent.Initialize(ctx, acp.InitializeParams{}); err != nil {
		t.Fatal(err)
	}
	session, err := proc.Agent.NewSession(ctx, acp.NewSessionParams{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := proc.Agent.Prompt(ctx, acp.PromptParams{SessionID: session.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("go")}}); err != nil {
		t.Fatal(err)
	}
	if got := handler.Calls(); got != 1 {
		t.Fatalf("steering calls = %d, want 1", got)
	}
	if got := len(comp.Requests()); got != 3 {
		t.Fatalf("requests = %d, want 3", got)
	}
	for _, request := range comp.Requests()[1:] {
		if slices.ContainsFunc(request.Messages, func(message llm.Message) bool { return message.Role == "user" && message.Content != "go" }) {
			t.Fatalf("unexpected queued user message: %+v", request.Messages)
		}
	}
}

func TestCancelResolvesPendingPermission(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.CancelGrace = 2 * time.Second
	})
	session := newSession(t, rt)
	script := permissionScript()
	script.Delay = 10 * time.Second
	fake.SetScript(script)
	sub := rt.Subscribe()
	t.Cleanup(func() { sub.Unsubscribe() })
	type result struct {
		stop acp.StopReason
		err  error
	}
	results := make(chan result, 1)
	go func() {
		stop, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("edit")})
		results <- result{stop: stop, err: err}
	}()
	waitEvent(t, sub, agent.EventPermissionRequest, 2*time.Second)
	if err := session.Cancel(context.Background()); err != nil {
		t.Fatal(err)
	}
	out := <-results
	if out.err != nil {
		t.Fatal(out.err)
	}
	if out.stop != acp.StopCancelled {
		t.Fatalf("stop reason = %q", out.stop)
	}
	outcomes := fake.Outcomes()
	if len(outcomes) != 1 || outcomes[0].Outcome != acp.PermissionCancelled {
		t.Fatalf("outcomes = %+v", outcomes)
	}
	waitState(t, session, agent.StateIdle)
	if !fake.HasCall(acp.MethodSessionCancel) {
		t.Fatal("session/cancel not sent")
	}
	resolved := waitEvent(t, sub, agent.EventPermissionResolved, time.Second)
	data, ok := resolved.Data.(agent.PermissionResolved)
	if !ok || !data.Cancelled {
		t.Fatalf("resolved = %+v", resolved.Data)
	}
	event := waitEvent(t, sub, agent.EventTurnEnd, time.Second)
	end, ok := event.Data.(agent.TurnEnd)
	if !ok || end.StopReason != acp.StopCancelled {
		t.Fatalf("turn end = %+v", event.Data)
	}
}

func TestCancelGraceExpiryKillsProcess(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.CancelGrace = 50 * time.Millisecond
	})
	session := newSession(t, rt)
	fake.SetScript(testkit.Script{IgnoreCancel: true, Delay: 10 * time.Second})
	type result struct {
		stop acp.StopReason
		err  error
	}
	results := make(chan result, 1)
	go func() {
		stop, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("long")})
		results <- result{stop: stop, err: err}
	}()
	waitState(t, session, agent.StateRunning)
	if err := session.Cancel(context.Background()); !errors.Is(err, agent.ErrCancelTimeout) {
		t.Fatalf("error = %v", err)
	}
	waitState(t, session, agent.StateFailed)
	out := <-results
	if out.err == nil {
		t.Fatal("expected prompt error after process kill")
	}
}

func TestCancelWhenIdleIsNoop(t *testing.T) {
	rt, _ := newRuntime(t, nil)
	session := newSession(t, rt)
	if err := session.Cancel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if session.State() != agent.StateIdle {
		t.Fatalf("state = %s", session.State())
	}
}

func TestCancelTimeoutFailsOnlyTheStuckSession(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.CancelGrace = 50 * time.Millisecond
	})
	fake.SetScript(testkit.Script{IgnoreCancel: true, Delay: 10 * time.Second})
	stuck := newSession(t, rt)
	healthy := newSession(t, rt)

	type result struct {
		stop acp.StopReason
		err  error
	}
	results := make(chan result, 1)
	go func() {
		stop, err := stuck.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("long")})
		results <- result{stop: stop, err: err}
	}()
	waitState(t, stuck, agent.StateRunning)
	if err := stuck.Cancel(context.Background()); !errors.Is(err, agent.ErrCancelTimeout) {
		t.Fatalf("cancel error = %v, want ErrCancelTimeout", err)
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case out := <-results:
		if !errors.Is(out.err, agent.ErrCancelTimeout) {
			t.Fatalf("prompt error = %v, want ErrCancelTimeout", out.err)
		}
	case <-timer.C:
		t.Fatal("prompt did not return after the cancel timeout")
	}
	waitState(t, stuck, agent.StateFailed)
	if _, err := stuck.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("again")}); !errors.Is(err, agent.ErrClosed) {
		t.Fatalf("failed session prompt error = %v, want ErrClosed", err)
	}

	fake.SetScript(testkit.Script{})
	stop, err := healthy.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("short")})
	if err != nil {
		t.Fatalf("healthy prompt error = %v", err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("healthy stop reason = %q", stop)
	}
	select {
	case <-fake.Conn().Done():
		t.Fatal("agent process was killed by the cancel timeout")
	default:
	}
	waitState(t, healthy, agent.StateIdle)
}

func TestCancelTimeoutLeavesRuntimeUsable(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.CancelGrace = 50 * time.Millisecond
	})
	fake.SetScript(testkit.Script{IgnoreCancel: true, Delay: 10 * time.Second})
	stuck := newSession(t, rt)
	go func() {
		_, _ = stuck.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("long")})
	}()
	waitState(t, stuck, agent.StateRunning)
	if err := stuck.Cancel(context.Background()); !errors.Is(err, agent.ErrCancelTimeout) {
		t.Fatalf("cancel error = %v, want ErrCancelTimeout", err)
	}
	fake.SetScript(testkit.Script{})
	replacement := newSession(t, rt)
	if _, err := replacement.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("next")}); err != nil {
		t.Fatalf("replacement prompt error = %v", err)
	}
}

type fakeStreamer struct {
	mu       sync.Mutex
	requests []llm.ChatRequest
	hook     func(ctx context.Context, req llm.ChatRequest, onDelta func(llm.Delta)) (llm.ChatResponse, error)
}

func (f *fakeStreamer) Complete(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	return llm.ChatResponse{Content: "non-stream", FinishReason: "stop"}, nil
}

func (f *fakeStreamer) Stream(ctx context.Context, req llm.ChatRequest, onDelta func(llm.Delta)) (llm.ChatResponse, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx, req, onDelta)
	}
	return llm.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
}

func (f *fakeStreamer) Requests() []llm.ChatRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]llm.ChatRequest(nil), f.requests...)
}

func chunkText(events []agent.Event, eventType agent.EventType) []string {
	var out []string
	for _, event := range events {
		if event.Type != eventType {
			continue
		}
		chunk, ok := event.Data.(agent.TextChunk)
		if !ok {
			continue
		}
		out = append(out, chunk.Content.Text)
	}
	return out
}

func TestPromptStreamsReasoningAndContent(t *testing.T) {
	comp := &fakeStreamer{hook: func(_ context.Context, _ llm.ChatRequest, onDelta func(llm.Delta)) (llm.ChatResponse, error) {
		onDelta(llm.Delta{Reasoning: "weigh "})
		onDelta(llm.Delta{Reasoning: "options"})
		onDelta(llm.Delta{Content: "final "})
		onDelta(llm.Delta{Content: "answer"})
		return llm.ChatResponse{Content: "final answer", Reasoning: "weigh options", FinishReason: "stop"}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, &fakeMCP{tools: testTools()})
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("do it")})
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn", stop)
	}
	events := drain(sub)
	thoughts := chunkText(events, agent.EventThoughtChunk)
	messages := chunkText(events, agent.EventMessageChunk)
	if len(thoughts) != 2 || thoughts[0] != "weigh " || thoughts[1] != "options" {
		t.Fatalf("thoughts = %q", thoughts)
	}
	if len(messages) != 2 || messages[0] != "final " || messages[1] != "answer" {
		t.Fatalf("messages = %q", messages)
	}
	firstMessage, firstThought := -1, -1
	for i, event := range events {
		switch event.Type {
		case agent.EventThoughtChunk:
			if firstThought < 0 {
				firstThought = i
			}
		case agent.EventMessageChunk:
			if firstMessage < 0 {
				firstMessage = i
			}
		}
	}
	if firstThought < 0 || firstMessage < 0 || firstThought > firstMessage {
		t.Fatalf("thought/message order = %d/%d in %v", firstThought, firstMessage, events)
	}
	if got := session.LastAssistantText(); got != "final answer" {
		t.Fatalf("assistant text = %q, want the streamed text once", got)
	}
	requests := comp.Requests()
	if len(requests) != 1 || requests[0].Model != "gpt-5" || requests[0].Provider != "openai" {
		t.Fatalf("requests = %+v", requests)
	}
}

func TestPromptEmitsReasoningFromAPlainCompleter(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Content: "answer", Reasoning: "why", FinishReason: "stop"}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, &fakeMCP{tools: testTools()})
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("do it")}); err != nil {
		t.Fatal(err)
	}
	events := drain(sub)
	thoughts := chunkText(events, agent.EventThoughtChunk)
	messages := chunkText(events, agent.EventMessageChunk)
	if len(thoughts) != 1 || thoughts[0] != "why" {
		t.Fatalf("thoughts = %q", thoughts)
	}
	if len(messages) != 1 || messages[0] != "answer" {
		t.Fatalf("messages = %q", messages)
	}
	if got := session.LastAssistantText(); got != "answer" {
		t.Fatalf("assistant text = %q", got)
	}
}

func TestPromptStreamsEachTurn(t *testing.T) {
	comp := &fakeStreamer{}
	comp.hook = func(_ context.Context, req llm.ChatRequest, onDelta func(llm.Delta)) (llm.ChatResponse, error) {
		if len(req.Messages) == 1 {
			onDelta(llm.Delta{Content: "let me look"})
			return llm.ChatResponse{
				Content:      "let me look",
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: "read", Arguments: `{"path":"a.go"}`}},
				FinishReason: "tool_calls",
			}, nil
		}
		onDelta(llm.Delta{Content: "done"})
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp}, &fakeMCP{tools: testTools()})
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("do it")})
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn", stop)
	}
	events := drain(sub)
	if messages := chunkText(events, agent.EventMessageChunk); len(messages) != 2 || messages[0] != "let me look" || messages[1] != "done" {
		t.Fatalf("messages = %q", messages)
	}
	if requests := comp.Requests(); len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
}

func TestRuntimeVersionWarningFollowsExpectVersion(t *testing.T) {
	cases := []struct {
		name          string
		expectVersion string
		want          bool
	}{
		{"unset skips the check", "", false},
		{"a mismatched expectation warns", "9.9.9", true},
		{"a matching expectation stays quiet", "1", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
			rt, _ := newRuntime(t, func(opts *agent.Options) {
				opts.Logger = logger
				opts.ExpectVersion = tc.expectVersion
			})
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := rt.Close(ctx); err != nil {
				t.Fatal(err)
			}
			got := strings.Contains(buf.String(), "unverified")
			if got != tc.want {
				t.Fatalf("unverified warning = %t, want %t: %s", got, tc.want, buf.String())
			}
		})
	}
}

func TestBorrowedPayloadsAreNotMutated(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) { o.Policy = allowAll() })
	session := newSession(t, rt)
	first := rt.Subscribe()
	second := rt.Subscribe()

	update := []byte(`{"sessionUpdate":"extension_update","payload":{"text":"shared"},"list":[1,2,3]}`)
	envelope := map[string]any{"sessionId": session.ID(), "update": json.RawMessage(update)}
	if err := fake.Notify(acp.MethodSessionUpdate, envelope); err != nil {
		t.Fatal(err)
	}
	eventA := waitEvent(t, first, agent.EventSessionUpdate, 3*time.Second)
	eventB := waitEvent(t, second, agent.EventSessionUpdate, 3*time.Second)
	dataA, ok := eventA.Data.(agent.SessionUpdateData)
	if !ok {
		t.Fatalf("event A data = %T", eventA.Data)
	}
	dataB, ok := eventB.Data.(agent.SessionUpdateData)
	if !ok {
		t.Fatalf("event B data = %T", eventB.Data)
	}
	if !bytes.Equal(dataA.Update, update) {
		t.Fatalf("event A update = %s", dataA.Update)
	}
	if !bytes.Equal(dataB.Update, update) {
		t.Fatalf("event B update = %s", dataB.Update)
	}
	if unsafe.SliceData(dataA.Update) != unsafe.SliceData(dataB.Update) {
		t.Fatal("subscribers did not share the borrowed update buffer")
	}
	snapshot := append([]byte(nil), dataA.Update...)

	if err := os.WriteFile(filepath.Join(session.Cwd(), "notes.txt"), []byte("a\nb\nc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var read acp.ReadTextFileResult
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: "notes.txt"}, &read); err != nil {
		t.Fatal(err)
	}
	if read.Content != "a\nb\nc\n" {
		t.Fatalf("read content = %q", read.Content)
	}
	if err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: "written.txt", Content: "hello"}, nil); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(filepath.Join(session.Cwd(), "written.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(written) != "hello" {
		t.Fatalf("written = %q", written)
	}
	if !bytes.Equal(dataA.Update, snapshot) {
		t.Fatal("handler path mutated the borrowed update seen by subscriber A")
	}
	if !bytes.Equal(dataB.Update, snapshot) {
		t.Fatal("handler path mutated the borrowed update seen by subscriber B")
	}
}
