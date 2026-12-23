package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

const failoverRunID = "run-abcdef"

func primaryModelConfig(primary []string) func() (spec.ModelConfig, error) {
	return func() (spec.ModelConfig, error) {
		return spec.ModelConfig{
			Roles: map[spec.Role][]string{spec.Home: primary},
		}, nil
	}
}

func stageSpec(t *testing.T, stage int) spec.NewSessionSpec {
	t.Helper()
	data, err := json.Marshal(map[string]any{"id": failoverRunID, "stage": stage})
	if err != nil {
		t.Fatal(err)
	}
	return spec.NewSessionSpec{Entries: []spec.Entry{{Type: workflow.MarkerType, Data: data}}}
}

func expectModel(t *testing.T, host *Host, want, what string) {
	t.Helper()
	if got := host.State().Model; got != want {
		t.Fatalf("%s model = %q, want %q", what, got, want)
	}
}

func lastSessionMeta(t *testing.T, f *hostFixture) *acp.SessionMeta {
	t.Helper()
	sessions := f.fake.NewSessions()
	if len(sessions) == 0 {
		t.Fatal("the session started none")
	}
	return sessions[len(sessions)-1].Meta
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
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageResearch)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-neon-low", "research")
	log.find(t, "Research: skipped antigravity/gemini-4-ghost — session start failed")
}

func TestNewSessionGivesExecuteALongPromptCacheRetention(t *testing.T) {
	f := newFixture(t, nil)
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageExecute)); err != nil {
		t.Fatal(err)
	}
	meta := lastSessionMeta(t, f)
	if meta == nil || meta.CacheRetention != spec.CacheRetentionLong {
		t.Fatalf("execute session cacheRetention = %+v, want %q", meta, spec.CacheRetentionLong)
	}
}

func TestNewSessionKeepsShortPromptCacheRetentionOutsideExecute(t *testing.T) {
	for _, stage := range []int{workflow.StageResearch, workflow.StageDesign, workflow.StagePlan} {
		t.Run(workflow.StageName(stage), func(t *testing.T) {
			f := newFixture(t, nil)
			f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
			if _, err := f.host.NewSession(t.Context(), stageSpec(t, stage)); err != nil {
				t.Fatal(err)
			}
			if meta := lastSessionMeta(t, f); meta != nil && meta.CacheRetention != "" {
				t.Fatalf("%s session cacheRetention = %q, want empty", workflow.StageName(stage), meta.CacheRetention)
			}
		})
	}
}

func TestHomeSessionKeepsShortPromptCacheRetention(t *testing.T) {
	f := newFixture(t, atHome)
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageExecute)); err != nil {
		t.Fatal(err)
	}
	if !f.host.homeInFront() {
		t.Fatal("home is not in front, so the test would not cover the home guard")
	}
	if meta := lastSessionMeta(t, f); meta != nil && meta.CacheRetention != "" {
		t.Fatalf("home session cacheRetention = %q, want empty", meta.CacheRetention)
	}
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
	_, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageResearch))
	if err == nil {
		t.Fatal("NewSession succeeded on an exhausted list")
	}
	var exhausted *failover.ExhaustedError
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
			"antigravity/gemini-4-carbon-low",
		})
	})
	f.fake.SetScript(testkit.Script{
		Delay:         5 * time.Millisecond,
		MessageChunks: []string{"\n⚠ RESOURCE_EXHAUSTED: quota exceeded\n"},
		PromptHook: func(context.Context, acp.PromptParams) {
			once.Do(func() { f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond}) })
		},
	})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageResearch)); err != nil {
		t.Fatal(err)
	}
	f.host.SendUserMessage("continue the research", spec.SendOpts{})
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) >= 2 && f.host.IsIdle() }, "the failed prompt and the retry")
	prompts := testkit.PromptTexts(f.fake.Prompts())
	if prompts[1] != "continue the research" {
		t.Fatalf("retry prompt = %q, want the original text", prompts[1])
	}
	if got := f.host.State().Model; got != "antigravity/gemini-4-carbon-low" {
		t.Fatalf("model = %q, want the fallback", got)
	}
	if got := f.host.LastAssistantStop(); got != "stop" {
		t.Fatalf("last stop = %q, want the retry to succeed", got)
	}
	log.find(t, "Research: switching antigravity/gemini-4-neon-high → antigravity/gemini-4-carbon-low (quota exhausted)")
}

func TestTurnFailoverStopsWhenTheListIsExhausted(t *testing.T) {
	log := &eventLog{}
	f := newFixture(t, func(opts *Options) {
		opts.Events = log.sink
		opts.ModelConfig = primaryModelConfig([]string{
			"antigravity/gemini-4-neon-high",
			"antigravity/gemini-4-carbon-low",
		})
	})
	f.fake.SetScript(testkit.Script{
		Delay:         5 * time.Millisecond,
		MessageChunks: []string{"\n⚠ RESOURCE_EXHAUSTED: quota exceeded\n"},
	})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageResearch)); err != nil {
		t.Fatal(err)
	}
	f.host.SendUserMessage("continue the research", spec.SendOpts{})
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) >= 2 && f.host.IsIdle() }, "the retry")
	testkit.WaitFor(t, 5*time.Second, func() bool {
		for _, notice := range log.notices() {
			if strings.Contains(notice, "switching antigravity/gemini-4-neon-high → antigravity/gemini-4-carbon-low") {
				return true
			}
		}
		return false
	}, "the switch notice")
	time.Sleep(100 * time.Millisecond)
	if got := len(f.fake.Prompts()); got != 2 {
		t.Fatalf("prompts = %d, want one retry only", got)
	}
	if got := f.host.LastAssistantStop(); got != coding.StopReasonError {
		t.Fatalf("last stop = %q, want the final error", got)
	}
}

func TestTurnFailoverBenchesAnExhaustedQuotaForAnHour(t *testing.T) {
	var elapsed atomic.Int64
	var once sync.Once
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = primaryModelConfig([]string{
			"antigravity/gemini-4-neon-high",
			"antigravity/gemini-4-carbon-low",
		})
	})
	f.host.ledger = failover.NewLedger(func() time.Time { return time.Unix(0, 0).Add(time.Duration(elapsed.Load())) })
	f.fake.SetScript(testkit.Script{
		Delay:         5 * time.Millisecond,
		MessageChunks: []string{"\n⚠ Individual quota reached\n"},
		PromptHook: func(context.Context, acp.PromptParams) {
			once.Do(func() { f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond}) })
		},
	})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageResearch)); err != nil {
		t.Fatal(err)
	}
	f.host.SendUserMessage("continue the research", spec.SendOpts{})
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) >= 2 && f.host.IsIdle() }, "the failed prompt and the retry")
	primary := "antigravity/gemini-4-neon-high"
	if ok, reason := f.host.ledger.Usable(primary); ok {
		t.Fatalf("%s = usable right after its quota ran out: %q", primary, reason)
	}
	elapsed.Add(int64(2 * time.Minute))
	if ok, reason := f.host.ledger.Usable(primary); ok {
		t.Fatalf("%s = usable two minutes after an exhausted quota with no reset time, want the one-hour probe: %q", primary, reason)
	}
	elapsed.Store(int64(time.Hour + time.Second))
	if ok, reason := f.host.ledger.Usable(primary); !ok {
		t.Fatalf("%s = unusable after an hour, want usable: %q", primary, reason)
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
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageResearch)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-carbon", "pinned stage")
	f.host.UnpinModel()
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageDesign)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-neon-high", "unpinned stage")
}

func TestAntigravityPinKeepsCanonicalPrefix(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = primaryModelConfig([]string{"antigravity/a", "antigravity/b"})
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if !f.host.PinModel("antigravity/a") {
		t.Fatal("PinModel failed")
	}
	list := f.host.leadList()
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

func (l *eventLog) count(kind agent.EventType) int {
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

func (l *eventLog) first(kind agent.EventType) (HostEvent, bool) {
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

func workerConfig(url string) spec.ModelConfig {
	return spec.ModelConfig{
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
	if _, err := fx.host.APIKey(context.Background(), spec.DriverProvider); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("driver key err = %v, want ErrUnsupported", err)
	}
	response, err := fx.host.Complete(context.Background(), spec.CompleteRequest{
		Model:        spec.ModelRef{Provider: "test", ID: "worker-model"},
		SystemPrompt: prompt.Content("be brief"),
		Messages:     []spec.Message{{Role: "user", Content: "hello"}},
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
	if _, err := fx.host.Complete(context.Background(), spec.CompleteRequest{Model: spec.ModelRef{Provider: spec.DriverProvider, ID: "x"}}); !errors.Is(err, ErrNoRuntime) {
		t.Fatalf("driver completion without agent processes = %v, want ErrNoRuntime", err)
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
	response, err := fx.host.Complete(context.Background(), spec.CompleteRequest{Model: spec.ModelRef{Provider: "test", ID: "worker-model"}})
	if err != nil {
		t.Fatal(err)
	}
	if response.StopReason != coding.StopReasonError || response.ErrorMessage == "" {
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
		return `{"choices":[{"message":{"role":"assistant","content":"{\"answers\":[{\"question\":\"verdict\",\"answer\":\"revise\",\"sure\":true,\"reason\":\"cite the failing tests\"}]}"},"finish_reason":"stop"}]}`
	})
	t.Setenv("TEST_API_KEY", "env-secret")
	fx := newFixture(t, func(opts *Options) {
		opts.AgentDir = t.TempDir()
		opts.Models = workerConfig(srv.URL)
	})
	judge := classifier.NewScopeChecker(fx.host.opts.Models, fx.host)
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
		opts.ModelConfig = func() (spec.ModelConfig, error) {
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

func (l *eventLog) all() []HostEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]HostEvent(nil), l.events...)
}

func TestTheModelPoolsFollowTheSettingsMidRun(t *testing.T) {
	var primary atomic.Pointer[[]string]
	primary.Store(&[]string{"antigravity/a", "antigravity/b"})
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = func() (spec.ModelConfig, error) { return primaryModelConfig(*primary.Load())() }
	})
	if list := f.host.leadList(); len(list) != 2 || list[0] != "antigravity/a" {
		t.Fatalf("primary list = %v", list)
	}
	primary.Store(&[]string{"antigravity/c"})
	if list := f.host.leadList(); len(list) != 1 || list[0] != "antigravity/c" {
		t.Fatalf("primary list after the change = %v, want [antigravity/c]", list)
	}
}

func TestAChangedPrimaryPoolMovesTheOpenStageAtItsNextTurn(t *testing.T) {
	log := &eventLog{}
	var primary atomic.Pointer[[]string]
	primary.Store(&[]string{"antigravity/gemini-4-neon-high", "antigravity/gemini-4-neon-low"})
	f := newFixture(t, func(opts *Options) {
		opts.Events = log.sink
		opts.ModelConfig = func() (spec.ModelConfig, error) { return primaryModelConfig(*primary.Load())() }
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageResearch)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-neon-high", "stage start")
	f.host.SendUserMessage("first", spec.SendOpts{})
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) >= 1 && f.host.IsIdle() }, "the first turn")
	expectModel(t, f.host, "antigravity/gemini-4-neon-high", "an unchanged pool")

	primary.Store(&[]string{"antigravity/gemini-4-neon-low"})
	f.host.SendUserMessage("second", spec.SendOpts{})
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) >= 2 && f.host.IsIdle() }, "the second turn")
	expectModel(t, f.host, "antigravity/gemini-4-neon-low", "the changed pool")
	log.find(t, "Research: switching antigravity/gemini-4-neon-high → antigravity/gemini-4-neon-low (the model settings changed)")
}

func TestTheEffortFollowsTheDefaultUntilTheRunSetsItsOwn(t *testing.T) {
	effort := "low"
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = primaryModelConfig([]string{"antigravity/gemini-4-neon"})
		opts.EffortNow = func() string { return effort }
	})
	if got := f.host.Current().Thinking; got != "low" {
		t.Fatalf("thinking = %q, want the default", got)
	}
	effort = "high"
	if got := f.host.Current().Thinking; got != "high" {
		t.Fatalf("thinking = %q, want the changed default", got)
	}
	f.host.SetThinking("medium")
	effort = "low"
	if got := f.host.Current().Thinking; got != "medium" {
		t.Fatalf("thinking = %q, want the run's own level", got)
	}
}

func TestAPrimaryEntrysEffortWinsOverTheDefault(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = primaryModelConfig([]string{"antigravity/gemini-4-neon:xhigh"})
		opts.EffortNow = func() string { return "low" }
	})
	if got := f.host.Current().Thinking; got != "xhigh" {
		t.Fatalf("thinking = %q, want the entry's level", got)
	}
	var levels []string
	for _, call := range f.fake.ConfigCalls() {
		if call.ConfigID == "thought_level" {
			levels = append(levels, call.Value)
		}
	}
	// The agent offers no xhigh, so its highest level stands in.
	if len(levels) == 0 || levels[len(levels)-1] != "high" {
		t.Fatalf("the agent was set to %q, want it left at high", levels)
	}
	f.host.SetThinking("medium")
	if got := f.host.Current().Thinking; got != "medium" {
		t.Fatalf("thinking = %q, want the run's own level", got)
	}
}

func TestTheQueueModesFollowTheSettingsUntilTheRunSetsItsOwn(t *testing.T) {
	steer := "all"
	f := newFixture(t, func(opts *Options) {
		opts.QueueModes = func() (string, string) { return steer, "" }
	})
	if got, _ := f.host.queue.Modes(); got != DeliveryAll {
		t.Fatalf("steering = %q, want the setting", got)
	}
	steer = "one-at-a-time"
	if got, _ := f.host.queue.Modes(); got != DeliveryOneAtATime {
		t.Fatalf("steering = %q, want the changed setting", got)
	}
	if err := f.host.SetSteeringMode("all"); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.host.queue.Modes(); got != DeliveryAll {
		t.Fatalf("steering = %q, want the run's own mode", got)
	}
}

func TestTheWorkspaceFollowsTheAddDirsSetting(t *testing.T) {
	extra := t.TempDir()
	var dirs []string
	f := newFixture(t, func(opts *Options) {
		opts.AddDirsNow = func() []string { return dirs }
	})
	input := map[string]any{"path": filepath.Join(extra, "a.txt")}
	if set, err := f.host.workspaceFor("read", input); err == nil && set.root == fspath.ResolveLenient(extra) {
		t.Fatal("a directory outside the run is a workspace before the setting names it")
	}
	dirs = []string{extra}
	set, err := f.host.workspaceFor("read", input)
	if err != nil || set.root != fspath.ResolveLenient(extra) {
		t.Fatalf("a directory the setting names now: %+v %v", set.root, err)
	}
	if !slices.Contains(f.host.sessionDirs(), fspath.ResolveLenient(extra)) && !slices.Contains(f.host.sessionDirs(), extra) {
		t.Fatalf("session dirs = %v, want %s", f.host.sessionDirs(), extra)
	}
}

type quotaDoer func(*http.Request) (*http.Response, error)

func (f quotaDoer) Do(req *http.Request) (*http.Response, error) { return f(req) }

func TestQuotaAsksTheChosenAccountAndCachesPerAccount(t *testing.T) {
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := store.SetSecret(settings.AccountSecretName("ollama-cloud", "default"), "key-default"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSecret(settings.AccountSecretName("ollama-cloud", "work"), "key-work"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var asked []string
	doer := quotaDoer(func(req *http.Request) (*http.Response, error) {
		key := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
		mu.Lock()
		asked = append(asked, key)
		mu.Unlock()
		remaining := 75.0
		if key == "key-work" {
			remaining = 25.0
		}
		body := fmt.Sprintf(`{"included":{"session":{"remaining_percent":%g,"resets_at":"2026-01-01T00:00:00Z"}}}`, remaining)
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: req}, nil
	})
	c := newEnvCore(t, WithSettings(store), WithDoer(doer))
	models := []string{"ollama-cloud/glm-4.6"}
	first, err := c.Quota(t.Context(), models, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || len(first[0].Buckets) == 0 || first[0].Buckets[0].Remaining != 0.75 {
		t.Fatalf("default quota = %+v, want the default account's 0.75", first)
	}
	if err := c.UseAccount("ollama-cloud", "work"); err != nil {
		t.Fatal(err)
	}
	second, err := c.Quota(t.Context(), models, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || len(second[0].Buckets) == 0 || second[0].Buckets[0].Remaining != 0.25 {
		t.Fatalf("work quota = %+v, want the work account's 0.25, not the cached default", second)
	}
	if _, err := c.Quota(t.Context(), models, false); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := append([]string(nil), asked...)
	mu.Unlock()
	if !slices.Equal(got, []string{"key-default", "key-work"}) {
		t.Fatalf("quota asked with keys %v, want [key-default key-work] once each", got)
	}
}

func TestQuotaCacheKeyFollowsTheDefaultAccount(t *testing.T) {
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := store.SetSecret(settings.AccountSecretName("ollama-cloud", "default"), "key-default"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSecret(settings.AccountSecretName("ollama-cloud", "work"), "key-work"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var asked []string
	doer := quotaDoer(func(req *http.Request) (*http.Response, error) {
		key := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
		mu.Lock()
		asked = append(asked, key)
		mu.Unlock()
		remaining := 75.0
		if key == "key-work" {
			remaining = 25.0
		}
		body := fmt.Sprintf(`{"included":{"session":{"remaining_percent":%g,"resets_at":"2026-01-01T00:00:00Z"}}}`, remaining)
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: req}, nil
	})
	c := newEnvCore(t, WithSettings(store), WithDoer(doer))
	models := []string{"ollama-cloud/glm-4.6"}
	if _, err := c.Quota(t.Context(), models, false); err != nil {
		t.Fatal(err)
	}
	if err := store.SetDefaultAccount("ollama-cloud", "work"); err != nil {
		t.Fatal(err)
	}
	got, err := c.Quota(t.Context(), models, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got[0].Buckets) == 0 || got[0].Buckets[0].Remaining != 0.25 {
		t.Fatalf("quota after the default changed = %+v, want the new default work's 0.25", got)
	}
	mu.Lock()
	keys := append([]string(nil), asked...)
	mu.Unlock()
	if !slices.Equal(keys, []string{"key-default", "key-work"}) {
		t.Fatalf("quota asked with keys %v, want [key-default key-work] after the default change", keys)
	}
}

func TestTheHostClientCarriesTheAccountSource(t *testing.T) {
	source := &accountSourceStub{}
	f := newFixture(t, func(opts *Options) { opts.Secrets = source })
	if f.host.client().Accounts == nil {
		t.Fatal("client.Accounts = nil, want the host's account source")
	}
}

func TestTheHostClientLeavesAccountsNilWithoutAnAccountSource(t *testing.T) {
	f := newFixture(t, func(opts *Options) { opts.Secrets = secretSourceStub{} })
	if f.host.client().Accounts != nil {
		t.Fatalf("client.Accounts = %T, want nil when the secrets are not an llm.AccountSource", f.host.client().Accounts)
	}
}

func TestUseAccountUpdatesLiveHostsAndEmitsTheChoice(t *testing.T) {
	log := &eventLog{}
	f := newFixture(t, func(opts *Options) { opts.Events = log.sink })
	c := &Core{runs: map[string]*Run{"r1": {id: "r1", host: f.host}}, order: []string{"r1"}}
	if err := c.UseAccount("antigravity", "work"); err != nil {
		t.Fatal(err)
	}
	if got := f.host.accountFor("antigravity"); got != "work" {
		t.Fatalf("host account = %q, want work", got)
	}
	if got := llm.AccountFor(f.host.accountCtx(context.Background()), "antigravity"); got != "work" {
		t.Fatalf("AccountFor = %q, want work through the host's chooser", got)
	}
	event, ok := log.first(EventAccountUpdate)
	if !ok {
		t.Fatal("no account_update event was emitted")
	}
	update, ok := event.Data.(AccountUpdate)
	if !ok || update.Provider != "antigravity" || update.Account != "work" || update.From != "" || update.Reason != "" {
		t.Fatalf("account_update data = %#v, want provider antigravity, account work, from empty, no reason", event.Data)
	}
}

func TestClearingAnAccountReturnsTheHostToDefault(t *testing.T) {
	log := &eventLog{}
	f := newFixture(t, func(opts *Options) { opts.Events = log.sink })
	c := &Core{runs: map[string]*Run{"r1": {id: "r1", host: f.host}}, order: []string{"r1"}}
	if err := c.UseAccount("antigravity", "work"); err != nil {
		t.Fatal(err)
	}
	if err := c.UseAccount("antigravity", ""); err != nil {
		t.Fatal(err)
	}
	if got := f.host.accountFor("antigravity"); got != "" {
		t.Fatalf("host account = %q, want the default after clearing", got)
	}
	events := log.all()
	var updates []AccountUpdate
	for _, event := range events {
		if event.Type != EventAccountUpdate {
			continue
		}
		if update, ok := event.Data.(AccountUpdate); ok {
			updates = append(updates, update)
		}
	}
	if len(updates) != 2 || updates[1].Account != "" || updates[1].From != "work" {
		t.Fatalf("account updates = %+v, want a clear from work to the default", updates)
	}
}

func TestUseAccountTellsALiveAgySessionToSwitchOnTheNextSession(t *testing.T) {
	log := &eventLog{}
	f := newFixture(t, func(opts *Options) { opts.Events = log.sink })
	hr := f.host.primaryRuntime()
	hr.mu.Lock()
	hr.key = spec.DriverProvider + ":gemini-4-neon-high"
	hr.mu.Unlock()
	c := &Core{runs: map[string]*Run{"r1": {id: "r1", host: f.host}}, order: []string{"r1"}}
	if err := c.UseAccount("antigravity", "work"); err != nil {
		t.Fatal(err)
	}
	log.find(t, "antigravity uses work from /new on")
}

func TestANewHostTakesTheAccountsFromItsOptions(t *testing.T) {
	f := newFixture(t, func(opts *Options) { opts.Accounts = map[string]string{"antigravity": "work"} })
	if got := f.host.accountFor("antigravity"); got != "work" {
		t.Fatalf("host account = %q, want work from the options", got)
	}
}

func TestAnAccountChosenWhileARunStartsReachesTheNewHost(t *testing.T) {
	t.Setenv("PATH", testkit.WriteAgyStub(t)+string(os.PathListSeparator)+os.Getenv("PATH"))
	fakeHost := testkit.NewACPHost()
	fakeHost.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	var c *Core
	starter := func(ctx context.Context, cfg acp.Config, args []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		if err := c.UseAccount("antigravity", "work"); err != nil {
			return nil, nil, nil, err
		}
		return fakeHost.Starter()(ctx, cfg, args)
	}
	c, _ = newScratchCore(t, WithStarter(starter), WithModel("antigravity/next"))
	run, err := c.StartRun(context.Background(), Task{Text: "hello", Cwd: testkit.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	if got := run.host.accountFor("antigravity"); got != "work" {
		t.Fatalf("new run's host account = %q, want work chosen during startup", got)
	}
}

func TestUnpinMovesTheIdleSessionAtOnce(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = primaryModelConfig([]string{"antigravity/gemini-4-neon-high"})
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if !f.host.PinModel("antigravity/gemini-4-carbon") {
		t.Fatal("PinModel failed")
	}
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageResearch)); err != nil {
		t.Fatal(err)
	}
	if got := f.host.Activity().Models; got.Current != "antigravity/gemini-4-carbon" || got.Pinned != got.Current || got.Lead != got.Current {
		t.Fatalf("pinned models = %+v", got)
	}
	f.host.UnpinModel()
	testkit.WaitFor(t, 5*time.Second, func() bool {
		return f.host.Activity().Models.Current == "antigravity/gemini-4-neon-high"
	}, "the unpinned session to move to the pool's first model without a turn")
	if got := f.host.Activity().Models; got.Pinned != "" || got.Lead != "antigravity/gemini-4-neon-high" {
		t.Fatalf("unpinned models = %+v", got)
	}
	if prompts := len(f.fake.Prompts()); prompts != 0 {
		t.Fatalf("prompts = %d, want the move to need none", prompts)
	}
}

func TestAChangedPrimaryPoolMovesTheIdleSessionAtOnce(t *testing.T) {
	var primary atomic.Pointer[[]string]
	primary.Store(&[]string{"antigravity/gemini-4-neon-high", "antigravity/gemini-4-neon-low"})
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = func() (spec.ModelConfig, error) { return primaryModelConfig(*primary.Load())() }
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageResearch)); err != nil {
		t.Fatal(err)
	}
	f.host.followSoon()
	if f.host.Activity().Busy {
		t.Fatal("an unchanged pool queued work")
	}
	primary.Store(&[]string{"antigravity/gemini-4-neon-low"})
	if got := f.host.Activity().Models.Lead; got != "antigravity/gemini-4-neon-low" {
		t.Fatalf("primary = %q, want the pool's new head as soon as it is set", got)
	}
	f.host.followSoon()
	testkit.WaitFor(t, 5*time.Second, func() bool {
		return f.host.Activity().Models.Current == "antigravity/gemini-4-neon-low"
	}, "the session to follow the pool without a turn")
}

func TestTheWindowIsTheCurrentModelsFromTheMomentItChanges(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = func() (spec.ModelConfig, error) {
			return spec.ModelConfig{
				Roles:          map[spec.Role][]string{spec.Home: {"antigravity/gemini-4-neon-high"}},
				ContextWindows: map[string]int{"antigravity/gemini-4-neon-high": 1_000_000, "antigravity/gemini-4-carbon": 200_000},
			}, nil
		}
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageResearch)); err != nil {
		t.Fatal(err)
	}
	if got := f.host.Activity().Usage.Window; got != 1_000_000 {
		t.Fatalf("window = %d, want the primary's", got)
	}
	if !f.host.PinModel("antigravity/gemini-4-carbon") {
		t.Fatal("PinModel failed")
	}
	if got := f.host.Activity().Usage.Window; got != 200_000 {
		t.Fatalf("window after the pin = %d, want the pinned model's", got)
	}
}

func TestAnAgentWorkerSaysWhatItThinksAndWrites(t *testing.T) {
	var got []toolloop.LoopEvent
	said := workerSaid{emit: func(event toolloop.LoopEvent) { got = append(got, event) }}
	chunk := func(kind agent.EventType, text string) {
		said.observe(agent.Event{Type: kind, Data: agent.TextChunk{Content: acp.TextBlock(text)}})
	}
	chunk(agent.EventThoughtChunk, "read the ")
	chunk(agent.EventThoughtChunk, "diff")
	chunk(agent.EventMessageChunk, "Looks ")
	said.observe(agent.Event{Type: agent.EventUsage})
	chunk(agent.EventMessageChunk, "fine.")
	said.observe(agent.Event{Type: agent.EventToolCall})
	chunk(agent.EventMessageChunk, "Done.")
	said.flush()
	want := []toolloop.LoopEvent{
		{Kind: toolloop.LoopThinking, Text: "read the diff"},
		{Kind: toolloop.LoopText, Text: "Looks fine."},
		{Kind: toolloop.LoopText, Text: "Done."},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("steps = %+v", got)
	}
}

func TestAPoolChangeKeepsAStageThatRunsTheFirstEntryAtItsEffort(t *testing.T) {
	log := &eventLog{}
	var primary atomic.Pointer[[]string]
	primary.Store(&[]string{"antigravity/gemini-4-neon:medium", "antigravity/gemini-4-neon-low"})
	f := newFixture(t, func(opts *Options) {
		opts.Events = log.sink
		opts.ModelConfig = func() (spec.ModelConfig, error) { return primaryModelConfig(*primary.Load())() }
	})
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageResearch)); err != nil {
		t.Fatal(err)
	}
	f.host.SendUserMessage("first", spec.SendOpts{})
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) >= 1 && f.host.IsIdle() }, "the first turn")

	primary.Store(&[]string{"antigravity/gemini-4-neon:medium"})
	f.host.SendUserMessage("second", spec.SendOpts{})
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) >= 2 && f.host.IsIdle() }, "the second turn")
	for _, notice := range log.notices() {
		if strings.Contains(notice, "switching") {
			t.Fatalf("notice %q, want the stage kept on the model it runs", notice)
		}
	}
}

func TestUnpinBeforeNextTurnRestoresAutomaticSelection(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = primaryModelConfig([]string{"antigravity/gemini-4-neon-high"})
	})
	if !f.host.PinModel("antigravity/gemini-4-carbon") {
		t.Fatal("could not pin")
	}
	f.host.UnpinModel()
	testkit.WaitFor(t, 5*time.Second, func() bool { return f.host.Activity().Models.Current == "antigravity/gemini-4-neon-high" }, "the original pool before another turn")
}

func TestUnpinCancelsPendingDriverSwitch(t *testing.T) {
	mgr := newStaticRuntimeManager(t, poolDefaultKey, "api", "antigravity")
	h := newPoolHost(t, mgr)
	if !h.PinModel("zai/glm-5.4") {
		t.Fatal("could not pin")
	}
	h.UnpinModel()
	if pending := h.sess.takePendingSwitch(); pending != "" {
		t.Fatalf("unpin left a pending switch to %q", pending)
	}
}
