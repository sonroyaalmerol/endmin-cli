package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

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
		Providers: map[string]modelconfig.Provider{
			"test": {BaseURL: url, Tools: modelconfig.BoolPtr(true), JSONSchema: modelconfig.BoolPtr(true)},
		},
		Roles: map[role.Role][]string{role.Reviewer: {"test/judge-model"}},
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
		Tools:        []ports.ToolSpec{{Name: "read", Parameters: json.RawMessage(`{"type":"object"}`)}},
		ToolChoice:   &ports.ToolChoice{Type: "function", Name: "read"},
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
	judge := endmin.NewJudge(fx.host.opts.Models, fx.host)
	verdict, reason, err := judge.Judge(context.Background(), "Refactor the scheduler", pipeline.Output{
		Stage:    pipeline.StageDesign,
		Outcome:  pipeline.OutcomeAdvance,
		Markdown: "## Decision\nUse approach B.\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if verdict != pipeline.VerdictRevise || reason != "cite the failing tests" {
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
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	if err := f.host.Start("Ship the parser rewrite"); err != nil {
		t.Fatal(err)
	}
	acptest.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.NewSessions()) > 0 }, "the research session")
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
	defaults.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	if err := defaults.host.Start("Ship the parser rewrite"); err != nil {
		t.Fatal(err)
	}
	acptest.WaitFor(t, 10*time.Second, func() bool { return len(defaults.fake.NewSessions()) > 0 }, "the default research session")
	models, err = defaults.host.Available(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) == 0 || models[0].ProviderName != ProviderName {
		t.Fatalf("default provider name = %+v, want %s", models, ProviderName)
	}
}
