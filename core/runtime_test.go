package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const failoverRunID = "run-abcdef"

func primaryModelConfig(primary []string) func() (endmin.ModelConfig, error) {
	return func() (endmin.ModelConfig, error) {
		return endmin.ModelConfig{
			Roles: map[spec.Role][]string{spec.Primary: primary},
		}, nil
	}
}

func stageSpec(t *testing.T, stage int) endmin.NewSessionSpec {
	t.Helper()
	data, err := json.Marshal(map[string]any{"id": failoverRunID, "stage": stage})
	if err != nil {
		t.Fatal(err)
	}
	return endmin.NewSessionSpec{Entries: []endmin.Entry{{Type: endmin.MarkerType, Data: data}}}
}

func expectModel(t *testing.T, host *Host, want, what string) {
	t.Helper()
	if got := host.State().Model; got != want {
		t.Fatalf("%s model = %q, want %q", what, got, want)
	}
}

func TestNewSessionSkipsAKeylessModel(t *testing.T) {
	log := &eventLog{}
	runnable := func(model string) (bool, string) {
		if model == "zai/missing" {
			return false, "no API key (Settings → Providers → Z.ai)"
		}
		return true, ""
	}
	f := newFixture(t, func(opts *Options) {
		opts.Runnable = runnable
		opts.Events = log.sink
		opts.ModelConfig = primaryModelConfig([]string{"zai/missing", "zai/working"})
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageDesign)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "zai/working", "design")
	log.find(t, "Design: skipped zai/missing — no API key (Settings → Providers → Z.ai)")
}

func TestNewSessionUsesThePrimaryList(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = primaryModelConfig([]string{
			"antigravity/gemini-4-neon-high",
			"antigravity/gemini-4-neon-low",
		})
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	for _, stage := range []int{endmin.StageResearch, endmin.StageDesign, endmin.StagePlan, endmin.StageExecute} {
		if _, err := f.host.NewSession(t.Context(), stageSpec(t, stage)); err != nil {
			t.Fatalf("stage %d: %v", stage, err)
		}
		expectModel(t, f.host, "antigravity/gemini-4-neon-high", fmt.Sprintf("stage %d", stage))
	}
}

func TestNewSessionWalksPastARejectedStart(t *testing.T) {
	log := &eventLog{}
	f := newFixture(t, func(opts *Options) {
		opts.Events = log.sink
		opts.ModelConfig = primaryModelConfig([]string{
			"antigravity/gemini-4-ghost",
			"antigravity/gemini-4-neon-low",
		})
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond, RejectModels: []string{"antigravity/gemini-4-ghost"}})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-neon-low", "research")
	log.find(t, "Research: skipped antigravity/gemini-4-ghost — session start failed")
}

func TestNewSessionExhaustsThePrimaryList(t *testing.T) {
	log := &eventLog{}
	f := newFixture(t, func(opts *Options) {
		opts.Events = log.sink
		opts.ModelConfig = primaryModelConfig([]string{
			"antigravity/gemini-4-neon-high",
			"antigravity/gemini-4-neon-low",
		})
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond, NewSessionErr: "session start failed", NewSessionFail: 2})
	_, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch))
	if err == nil {
		t.Fatal("NewSession succeeded on an exhausted list")
	}
	var exhausted *llm.FailoverExhaustedError
	if !errors.As(err, &exhausted) {
		t.Fatalf("error = %v, want an ExhaustedError", err)
	}
	if exhausted.Slot != "Research" || len(exhausted.Attempts) != 2 {
		t.Fatalf("exhausted = %+v", exhausted)
	}
	if !strings.Contains(err.Error(), "Research: all models exhausted") || !strings.Contains(err.Error(), "session start failed") {
		t.Fatalf("error = %q", err.Error())
	}
}

func TestTurnFailoverRepromptsOnTheNextModel(t *testing.T) {
	var once sync.Once
	log := &eventLog{}
	f := newFixture(t, func(opts *Options) {
		opts.Events = log.sink
		opts.ModelConfig = primaryModelConfig([]string{
			"antigravity/gemini-4-neon-high",
			"antigravity/gemini-4-neon-low",
		})
	})
	f.fake.SetScript(testkit.Script{
		Delay:         5 * time.Millisecond,
		MessageChunks: []string{"resource_exhausted: quota exceeded"},
		PromptHook: func(context.Context, acp.PromptParams) {
			once.Do(func() { f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond}) })
		},
	})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
		t.Fatal(err)
	}
	f.host.SendUserMessage("continue the research", endmin.SendOpts{})
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) >= 2 && f.host.IsIdle() }, "the failed prompt and the retry")
	prompts := testkit.PromptTexts(f.fake.Prompts())
	if prompts[1] != "continue the research" {
		t.Fatalf("retry prompt = %q, want the original text", prompts[1])
	}
	if got := f.host.State().Model; got != "antigravity/gemini-4-neon-low" {
		t.Fatalf("model = %q, want the fallback", got)
	}
	if got := f.host.LastAssistantStop(); got != "stop" {
		t.Fatalf("last stop = %q, want the retry to succeed", got)
	}
	log.find(t, "Research: switching antigravity/gemini-4-neon-high → antigravity/gemini-4-neon-low (quota exhausted)")
}

func TestTurnFailoverStopsWhenTheListIsExhausted(t *testing.T) {
	log := &eventLog{}
	f := newFixture(t, func(opts *Options) {
		opts.Events = log.sink
		opts.ModelConfig = primaryModelConfig([]string{
			"antigravity/gemini-4-neon-high",
			"antigravity/gemini-4-neon-low",
		})
	})
	f.fake.SetScript(testkit.Script{
		Delay:         5 * time.Millisecond,
		MessageChunks: []string{"resource_exhausted: quota exceeded"},
	})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
		t.Fatal(err)
	}
	f.host.SendUserMessage("continue the research", endmin.SendOpts{})
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) >= 2 && f.host.IsIdle() }, "the retry")
	testkit.WaitFor(t, 5*time.Second, func() bool {
		for _, notice := range log.notices() {
			if strings.Contains(notice, "switching antigravity/gemini-4-neon-high → antigravity/gemini-4-neon-low") {
				return true
			}
		}
		return false
	}, "the switch notice")
	time.Sleep(100 * time.Millisecond)
	if got := len(f.fake.Prompts()); got != 2 {
		t.Fatalf("prompts = %d, want one retry only", got)
	}
	if got := f.host.LastAssistantStop(); got != endmin.StopReasonError {
		t.Fatalf("last stop = %q, want the final error", got)
	}
}

func TestPinSurvivesStageTransitionsAndEngineSetModelDoesNotPin(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = primaryModelConfig([]string{"antigravity/gemini-4-neon-high"})
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageDesign)); err != nil {
		t.Fatal(err)
	}
	if !f.host.PinModel("antigravity/gemini-4-carbon") {
		t.Fatal("PinModel failed")
	}
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StagePlan)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-carbon", "plan")
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageDesign)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-carbon", "design")
	if !f.host.SetModel(endmin.ModelRef{Provider: endmin.DriverProvider, ID: "gemini-4-neon-low"}) {
		t.Fatal("SetModel failed")
	}
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StagePlan)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-carbon", "plan")
}

func TestExplicitModelPinLeadsEverySession(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.Pin = "antigravity/gemini-4-carbon"
		opts.ModelConfig = primaryModelConfig([]string{
			"antigravity/gemini-4-neon-high",
			"antigravity/gemini-4-neon-low",
		})
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	for _, stage := range []int{endmin.StageResearch, endmin.StageDesign} {
		if _, err := f.host.NewSession(t.Context(), stageSpec(t, stage)); err != nil {
			t.Fatalf("stage %d: %v", stage, err)
		}
		expectModel(t, f.host, "antigravity/gemini-4-carbon", "stage")
	}
}

func TestDefaultModelDoesNotPin(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.Model = "antigravity/gemini-4-carbon"
		opts.ModelConfig = primaryModelConfig([]string{"antigravity/gemini-4-neon-high"})
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	for _, stage := range []int{endmin.StageResearch, endmin.StageDesign} {
		if _, err := f.host.NewSession(t.Context(), stageSpec(t, stage)); err != nil {
			t.Fatalf("stage %d: %v", stage, err)
		}
		expectModel(t, f.host, "antigravity/gemini-4-neon-high", "stage")
	}
}

func TestPrimaryStartAnnouncesTheModelBeforeTheSession(t *testing.T) {
	log := &eventLog{}
	f := newFixture(t, func(opts *Options) {
		opts.Events = log.sink
		opts.ModelConfig = primaryModelConfig([]string{"antigravity/gemini-4-carbon"})
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	for _, tt := range []struct {
		stage int
		want  string
	}{
		{endmin.StageResearch, "antigravity/gemini-4-carbon"},
		{endmin.StageDesign, "antigravity/gemini-4-carbon"},
	} {
		log.mu.Lock()
		log.events = nil
		log.mu.Unlock()
		if _, err := f.host.NewSession(t.Context(), stageSpec(t, tt.stage)); err != nil {
			t.Fatalf("stage %d: %v", tt.stage, err)
		}
		log.mu.Lock()
		events := append([]HostEvent(nil), log.events...)
		log.mu.Unlock()
		modelAt, startAt := -1, -1
		model := ""
		for i, event := range events {
			switch event.Type {
			case EventModelUpdate:
				modelAt = i
				if data, ok := event.Data.(map[string]any); ok {
					model, _ = data["model"].(string)
				}
			case EventSessionStart:
				startAt = i
			}
		}
		if modelAt < 0 || startAt < 0 {
			t.Fatalf("stage %d: events = %#v", tt.stage, events)
		}
		if modelAt > startAt {
			t.Fatalf("stage %d: model_update at %d after session_start at %d", tt.stage, modelAt, startAt)
		}
		if model != tt.want {
			t.Fatalf("stage %d: announced model = %q, want %q", tt.stage, model, tt.want)
		}
	}
}

func TestUnpinRestoresThePrimaryList(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = primaryModelConfig([]string{"antigravity/gemini-4-neon-high"})
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if !f.host.PinModel("antigravity/gemini-4-carbon") {
		t.Fatal("PinModel failed")
	}
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-carbon", "pinned stage")
	f.host.UnpinModel()
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageDesign)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-neon-high", "unpinned stage")
}

func TestPrimaryListWithoutAConfigKeepsTheDesiredModel(t *testing.T) {
	f := newFixture(t, nil)
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if list := f.host.primaryList(); len(list) != 0 {
		t.Fatalf("primary list = %v, want empty without a config", list)
	}
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageDesign)); err != nil {
		t.Fatal(err)
	}
	if got := f.host.State().Model; got == "" {
		t.Fatal("the session has no model")
	}
}

func TestAntigravityPinKeepsCanonicalPrefix(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = primaryModelConfig([]string{"antigravity/a", "antigravity/b"})
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if !f.host.PinModel("antigravity/a") {
		t.Fatal("PinModel failed")
	}
	list := f.host.primaryList()
	if len(list) != 2 || list[0] != "antigravity/a" || list[1] != "antigravity/b" {
		t.Fatalf("primary list = %v, want [antigravity/a antigravity/b]", list)
	}
}

type eventLog struct {
	mu     sync.Mutex
	events []HostEvent
}

func (l *eventLog) sink(event HostEvent) {
	l.mu.Lock()
	l.events = append(l.events, event)
	l.mu.Unlock()
}

func (l *eventLog) count(kind EventType) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	total := 0
	for _, event := range l.events {
		if event.Type == kind {
			total++
		}
	}
	return total
}

func (l *eventLog) first(kind EventType) (HostEvent, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, event := range l.events {
		if event.Type == kind {
			return event, true
		}
	}
	return HostEvent{}, false
}

func (l *eventLog) notices() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, 0, len(l.events))
	for _, event := range l.events {
		if event.Type != EventUINotify {
			continue
		}
		if data, ok := event.Data.(uiNotify); ok {
			out = append(out, data.Message)
		}
	}
	return out
}

func (l *eventLog) find(t *testing.T, text string) {
	t.Helper()
	testkit.WaitFor(t, 5*time.Second, func() bool {
		for _, notice := range l.notices() {
			if strings.Contains(notice, text) {
				return true
			}
		}
		return false
	}, "the notice containing "+text)
}

func TestNewFailsOnAgentFallback(t *testing.T) {
	var events eventLog
	logFile := filepath.Join(t.TempDir(), "acp.log")
	fakeHost := testkit.NewACPHost()
	fakeHost.SetScript(testkit.Script{NewSessionHook: func(context.Context, acp.NewSessionParams) {
		file, err := os.OpenFile(logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Errorf("open the log: %v", err)
			return
		}
		_, writeErr := fmt.Fprintf(file, "Agent %q not found, falling back to default\n", agent.AgyAgentName)
		closeErr := file.Close()
		if writeErr != nil {
			t.Errorf("write the log: %v", writeErr)
		}
		if closeErr != nil {
			t.Errorf("close the log: %v", closeErr)
		}
	}})
	rt, err := agent.New(t.Context(), agent.Options{Starter: fakeHost.Starter(), FileSystem: true, CancelGrace: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rt.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	profile := &agent.AgyProfile{Name: agent.AgyAgentName, LogFile: logFile}
	opts := Options{AgentDir: t.TempDir(), Cwd: testkit.GitRepo(t), Events: events.sink, AgentProfile: profile}
	if _, err := NewHost(context.Background(), rt, opts); !errors.Is(err, agent.ErrAgyAgentFallback) {
		t.Fatalf("New error = %v, want ErrAgentFallback", err)
	}
	event, ok := events.first(EventAgentFallback)
	if !ok {
		t.Fatal("no agent_fallback event")
	}
	payload, ok := event.Data.(AgentFallback)
	if !ok || payload.Agent != agent.AgyAgentName || payload.LogFile != logFile {
		t.Fatalf("agent_fallback payload = %+v", event.Data)
	}
	if events.count(EventError) == 0 {
		t.Fatal("no error event for the fallback")
	}
}

func TestNewSessionEmitsAgentUnverified(t *testing.T) {
	var events eventLog
	logFile := filepath.Join(t.TempDir(), "missing.log")
	f := newFixture(t, func(opts *Options) {
		opts.Events = events.sink
		opts.AgentProfile = &agent.AgyProfile{Name: agent.AgyAgentName, LogFile: logFile}
	})
	f.host.fallbackWait = time.Millisecond
	if got := events.count(EventAgentUnverified); got != 1 {
		t.Fatalf("agent_unverified events = %d, want 1", got)
	}
	event, _ := events.first(EventAgentUnverified)
	payload, ok := event.Data.(AgentFallback)
	if !ok || payload.Agent != agent.AgyAgentName || payload.LogFile != logFile {
		t.Fatalf("agent_unverified payload = %+v", event.Data)
	}
	if _, err := f.host.NewSession(context.Background(), endmin.NewSessionSpec{}); err != nil {
		t.Fatal(err)
	}
	if got := events.count(EventAgentUnverified); got != 1 {
		t.Fatalf("agent_unverified events after a second session = %d, want 1", got)
	}
}

func TestNativeToolCallStopsRun(t *testing.T) {
	var events eventLog
	logFile := filepath.Join(t.TempDir(), "acp.log")
	if err := os.WriteFile(logFile, []byte("started\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, func(opts *Options) {
		opts.Events = events.sink
		opts.AgentProfile = &agent.AgyProfile{Name: agent.AgyAgentName, LogFile: logFile}
	})
	f.host.fallbackWait = time.Millisecond
	f.fake.SetScript(testkit.Script{
		Delay: 2 * time.Second,
		ToolCalls: []acp.ToolCall{
			{ToolCallID: "call-native", Name: "run_command", Kind: acp.ToolKindExecute, Status: acp.ToolStatusInProgress},
		},
	})
	if err := f.host.Start("Ship the parser rewrite"); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return events.count(EventAgentFallback) == 1 }, "the agent_fallback event")
	event, _ := events.first(EventAgentFallback)
	payload, ok := event.Data.(AgentFallback)
	if !ok || payload.Reason != "native tool run_command" || payload.Agent != agent.AgyAgentName {
		t.Fatalf("agent_fallback payload = %+v", event.Data)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return f.host.IsIdle() }, "the cancelled turn")
	testkit.WaitFor(t, 5*time.Second, func() bool {
		select {
		case <-f.host.driverDone:
			return true
		default:
			return false
		}
	}, "the stopped driver")
	if got := f.host.governanceNotices(); len(got) != 0 {
		t.Fatalf("governance notices = %v, want none", got)
	}
	if events.count(EventError) == 0 {
		t.Fatal("no error event for the native tool call")
	}
	if events.count(EventPolicyViolation) != 0 {
		t.Fatal("a fallback native call was reported as a policy violation")
	}
}

type chatServer struct {
	mu       sync.Mutex
	requests []map[string]any
	reply    func(index int, request map[string]any) string
}

func newChatServer(t *testing.T, reply func(index int, request map[string]any) string) (*chatServer, *httptest.Server) {
	t.Helper()
	server := &chatServer{reply: reply}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			return
		}
		var request map[string]any
		if err := json.Unmarshal(body, &request); err != nil {
			t.Errorf("decode body: %v", err)
		}
		server.mu.Lock()
		index := len(server.requests)
		server.requests = append(server.requests, request)
		server.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, server.reply(index, request)); err != nil {
			t.Errorf("write reply: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return server, srv
}

func (s *chatServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func (s *chatServer) request(index int) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[index]
}

func chatReply(content string, toolCall bool) string {
	if !toolCall {
		encoded, err := json.Marshal(content)
		if err != nil {
			return `{"choices":[]}`
		}
		return `{"choices":[{"message":{"role":"assistant","content":` + string(encoded) + `},"finish_reason":"stop"}],"usage":{"total_tokens":7}}`
	}
	encoded, err := json.Marshal(content)
	if err != nil {
		return `{"choices":[]}`
	}
	return `{"choices":[{"message":{"role":"assistant","content":` + string(encoded) + `,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"read","arguments":"{\"path\":\"a.go\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"total_tokens":7}}`
}

func workerConfig(url string) endmin.ModelConfig {
	return endmin.ModelConfig{
		Providers: map[string]spec.Provider{
			"test": {BaseURL: url, Tools: spec.BoolPtr(true), JSONSchema: spec.BoolPtr(true)},
		},
		Roles: map[spec.Role][]string{spec.Reviewer: {"test/judge-model"}},
	}
}

func TestHostCompleteRoundTrip(t *testing.T) {
	server, srv := newChatServer(t, func(int, map[string]any) string {
		return chatReply("the answer", true)
	})
	t.Setenv("TEST_API_KEY", "env-secret")
	fx := newFixture(t, func(opts *Options) {
		opts.AgentDir = t.TempDir()
		opts.Models = workerConfig(srv.URL)
	})
	key, err := fx.host.APIKey(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if key != "env-secret" {
		t.Fatalf("key = %q", key)
	}
	if _, err := fx.host.APIKey(context.Background(), endmin.DriverProvider); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("driver key err = %v, want ErrUnsupported", err)
	}
	response, err := fx.host.Complete(context.Background(), endmin.CompleteRequest{
		Model:        endmin.ModelRef{Provider: "test", ID: "worker-model"},
		SystemPrompt: "be brief",
		Messages:     []endmin.Message{{Role: "user", Content: "hello"}},
		MaxTokens:    256,
		Tools:        []spec.ToolSpec{{Name: "read", Parameters: json.RawMessage(`{"type":"object"}`)}},
		ToolChoice:   &spec.ToolChoice{Type: "function", Name: "read"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Content) != 1 || response.Content[0].Type != "text" || response.Content[0].Text != "the answer" {
		t.Fatalf("content = %+v", response.Content)
	}
	if len(response.ToolCalls) != 1 || response.ToolCalls[0].Name != "read" || response.ToolCalls[0].Arguments != `{"path":"a.go"}` {
		t.Fatalf("tool calls = %+v", response.ToolCalls)
	}
	if response.StopReason != "tool_calls" {
		t.Fatalf("stop reason = %q", response.StopReason)
	}
	if !strings.Contains(string(response.Usage), "total_tokens") {
		t.Fatalf("usage = %s", response.Usage)
	}
	if server.count() != 1 {
		t.Fatalf("requests = %d", server.count())
	}
	request := server.request(0)
	if request["model"] != "worker-model" || request["max_tokens"] != float64(256) {
		t.Fatalf("request = %v", request)
	}
	messages, _ := request["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("messages = %v", messages)
	}
	choice, _ := request["tool_choice"].(map[string]any)
	if choice["type"] != "function" {
		t.Fatalf("tool_choice = %v", request["tool_choice"])
	}
	if _, err := fx.host.Complete(context.Background(), endmin.CompleteRequest{Model: endmin.ModelRef{Provider: endmin.DriverProvider, ID: "x"}}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("driver completion err = %v, want ErrUnsupported", err)
	}
}

func TestHostCompleteMapsAnEmptyReplyToAnError(t *testing.T) {
	_, srv := newChatServer(t, func(int, map[string]any) string {
		return `{"choices":[{"message":{"role":"assistant","content":""},"finish_reason":""}]}`
	})
	t.Setenv("TEST_API_KEY", "env-secret")
	fx := newFixture(t, func(opts *Options) {
		opts.AgentDir = t.TempDir()
		opts.Models = workerConfig(srv.URL)
	})
	response, err := fx.host.Complete(context.Background(), endmin.CompleteRequest{Model: endmin.ModelRef{Provider: "test", ID: "worker-model"}})
	if err != nil {
		t.Fatal(err)
	}
	if response.StopReason != endmin.StopReasonError || response.ErrorMessage == "" {
		t.Fatalf("response = %+v", response)
	}
}

func TestHostKeyFileResolution(t *testing.T) {
	dir := t.TempDir()
	fx := newFixture(t, func(opts *Options) {
		opts.AgentDir = dir
		opts.Models = workerConfig("https://example.test/v1")
	})
	keysDir := dir + "/" + llm.KeysDirName
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keysDir+"/test", []byte("file-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := fx.host.APIKey(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if key != "file-secret" {
		t.Fatalf("key = %q", key)
	}
}

func TestJudgeUsesAConfiguredWorkerModel(t *testing.T) {
	server, srv := newChatServer(t, func(index int, request map[string]any) string {
		if index != 0 {
			t.Errorf("the judge called the provider %d times", index+1)
		}
		format, ok := request["response_format"].(map[string]any)
		if !ok || format["type"] != "json_schema" {
			t.Errorf("response_format = %v, want strict json schema", request["response_format"])
		}
		return `{"choices":[{"message":{"role":"assistant","content":"{\"verdict\":\"revise\",\"reason\":\"cite the failing tests\"}"},"finish_reason":"stop"}]}`
	})
	t.Setenv("TEST_API_KEY", "env-secret")
	fx := newFixture(t, func(opts *Options) {
		opts.AgentDir = t.TempDir()
		opts.Models = workerConfig(srv.URL)
	})
	judge := llm.NewScopeChecker(fx.host.opts.Models, fx.host)
	verdict, reason, err := judge.Judge(context.Background(), "Refactor the scheduler", spec.StageOutput{
		Stage:    spec.StageDesign,
		Outcome:  spec.OutcomeAdvance,
		Markdown: "## Decision\nUse approach B.\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if verdict != spec.VerdictRevise || reason != "cite the failing tests" {
		t.Fatalf("verdict = %q %q, want a real classifier verdict", verdict, reason)
	}
	if server.count() != 1 {
		t.Fatalf("requests = %d", server.count())
	}
	providerRequest := server.request(0)
	if providerRequest["model"] != "judge-model" {
		t.Fatalf("model = %v", providerRequest["model"])
	}
}

func TestAvailableNamesTheConfiguredProvider(t *testing.T) {
	f := newFixture(t, func(opts *Options) { opts.ProviderName = "ACP" })
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if err := f.host.Start("Ship the parser rewrite"); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.NewSessions()) > 0 }, "the research session")
	models, err := f.host.Available(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) == 0 {
		t.Fatal("the host advertised no models")
	}
	for _, model := range models {
		if model.ProviderName != "ACP" {
			t.Fatalf("provider name = %q, want ACP", model.ProviderName)
		}
	}
	defaults := newFixture(t, nil)
	defaults.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if err := defaults.host.Start("Ship the parser rewrite"); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(defaults.fake.NewSessions()) > 0 }, "the default research session")
	models, err = defaults.host.Available(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) == 0 || models[0].ProviderName != ProviderName {
		t.Fatalf("default provider name = %+v, want %s", models, ProviderName)
	}
}

type stubSecrets map[string]string

func (s stubSecrets) Secret(name string) (string, bool, error) {
	value, ok := s[name]
	return value, ok, nil
}

func TestHostUsesTheInjectedModelConfigAndSecrets(t *testing.T) {
	server, srv := newChatServer(t, func(int, map[string]any) string {
		return chatReply("the answer", false)
	})
	t.Setenv("TEST_API_KEY", "env-secret")
	cfg := workerConfig(srv.URL)
	fx := newFixture(t, func(opts *Options) {
		opts.AgentDir = t.TempDir()
		opts.ModelConfig = func() (endmin.ModelConfig, error) {
			return cfg, nil
		}
		opts.Secrets = stubSecrets{"provider/test": "db-secret"}
	})
	if _, ok := fx.host.Find("test", "judge-model"); !ok {
		t.Fatal("the injected model config was not applied")
	}
	key, err := fx.host.APIKey(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if key != "db-secret" {
		t.Fatalf("key = %q, want the injected secret", key)
	}
	if server.count() != 0 {
		t.Fatalf("requests = %d, want the key to resolve without a call", server.count())
	}
}
