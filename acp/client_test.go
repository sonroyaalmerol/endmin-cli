package acp_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type updates struct {
	mu    sync.Mutex
	kinds []string
	texts []string
}

func (u *updates) SessionUpdate(_ context.Context, envelope acp.SessionUpdateEnvelope) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.kinds = append(u.kinds, envelope.Update.Kind)
	if chunk, ok := envelope.Update.AgentMessageChunk(); ok {
		u.texts = append(u.texts, chunk.Content.Text)
	}
}

func handlerWith(u *updates) acp.ClientHandlers {
	return acp.ClientHandlers{Update: u.SessionUpdate}
}

func newAgent(t *testing.T, handler acp.ClientHandler) (*acp.Agent, *testkit.FakeACP) {
	t.Helper()
	conn, fake := testkit.NewFakeACPPair(t.Context())
	t.Cleanup(func() {
		testkit.Close(t, conn, fake.Conn())
	})
	return acp.NewAgent(conn, handler), fake
}

func TestAgentInitializeSessionAndPrompt(t *testing.T) {
	u := &updates{}
	agent, fake := newAgent(t, handlerWith(u))
	ctx := context.Background()
	info, err := agent.Initialize(ctx, acp.InitializeParams{})
	if err != nil {
		t.Fatal(err)
	}
	if info.ProtocolVersion != acp.ProtocolVersion || info.AgentInfo.Name != "acptest" {
		t.Fatalf("info = %+v", info)
	}
	if fake.InitializeParams().ProtocolVersion != 1 {
		t.Fatalf("initialize params = %+v", fake.InitializeParams())
	}
	session, err := agent.NewSession(ctx, acp.NewSessionParams{Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	if session.SessionID != "session-1" || session.Models == nil || len(session.Models.AvailableModels) != 2 {
		t.Fatalf("session = %+v", session)
	}
	if session.Modes == nil || len(session.Modes.AvailableModes) != 3 {
		t.Fatalf("modes = %+v", session.Modes)
	}
	if err := agent.SetMode(ctx, session.SessionID, "plan"); err != nil {
		t.Fatal(err)
	}
	result, err := agent.SetConfigOption(ctx, session.SessionID, "thought_level", "medium")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.ConfigOptions) != 1 || result.ConfigOptions[0].CurrentValue != "medium" {
		t.Fatalf("config options = %+v", result.ConfigOptions)
	}
	fake.SetScript(testkit.Script{MessageChunks: []string{"hello", " world"}})
	prompted, err := agent.Prompt(ctx, acp.PromptParams{SessionID: session.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	if prompted.StopReason != acp.StopEndTurn {
		t.Fatalf("stop reason = %q", prompted.StopReason)
	}
	testkit.WaitFor(t, 3*time.Second, func() bool {
		u.mu.Lock()
		defer u.mu.Unlock()
		return len(u.texts) == 2
	}, "update notifications")
	if strings.Join(u.texts, "") != "hello world" {
		t.Fatalf("texts = %v", u.texts)
	}
	prompts := fake.Prompts()
	if len(prompts) != 1 || prompts[0].SessionID != session.SessionID || len(prompts[0].Prompt) != 1 || prompts[0].Prompt[0].Text != "hi" {
		t.Fatalf("prompts = %+v", prompts)
	}
	if fake.ModeCalls()[0].ModeID != "plan" {
		t.Fatalf("mode calls = %+v", fake.ModeCalls())
	}
}

func TestPermissionRequestAnswered(t *testing.T) {
	u := &updates{}
	agent, fake := newAgent(t, acp.ClientHandlers{
		Update: u.SessionUpdate,
		Permission: func(_ context.Context, req acp.PermissionRequest) (acp.PermissionOutcome, error) {
			if len(req.Options) != 2 {
				t.Errorf("options = %+v", req.Options)
			}
			return acp.Selected("allow-once"), nil
		},
	})
	ctx := context.Background()
	if _, err := agent.Initialize(ctx, acp.InitializeParams{}); err != nil {
		t.Fatal(err)
	}
	session, err := agent.NewSession(ctx, acp.NewSessionParams{Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	fake.SetScript(testkit.Script{
		Permission: &acp.PermissionRequest{ToolCall: acp.ToolCallUpdate{ToolCallID: "tc1", Kind: acp.ToolKindEdit}},
	})
	if _, err := agent.Prompt(ctx, acp.PromptParams{SessionID: session.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("edit")}}); err != nil {
		t.Fatal(err)
	}
	if fake.PermissionCount() != 1 {
		t.Fatalf("permission count = %d", fake.PermissionCount())
	}
	outcomes := fake.Outcomes()
	if len(outcomes) != 1 || outcomes[0].Outcome != acp.PermissionSelected || outcomes[0].OptionID != "allow-once" {
		t.Fatalf("outcomes = %+v", outcomes)
	}
}

func TestCancelResolvesPromptAsCancelled(t *testing.T) {
	u := &updates{}
	agent, fake := newAgent(t, handlerWith(u))
	ctx := context.Background()
	if _, err := agent.Initialize(ctx, acp.InitializeParams{}); err != nil {
		t.Fatal(err)
	}
	session, err := agent.NewSession(ctx, acp.NewSessionParams{Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	fake.SetScript(testkit.Script{Delay: 10 * time.Second, MessageChunks: []string{"working"}})
	resultCh := make(chan acp.PromptResult, 1)
	errCh := make(chan error, 1)
	go func() {
		result, err := agent.Prompt(ctx, acp.PromptParams{SessionID: session.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("long")}})
		resultCh <- result
		errCh <- err
	}()
	testkit.WaitFor(t, 3*time.Second, func() bool { return fake.ActivePrompts() == 1 }, "active prompt")
	if err := agent.Cancel(session.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	if result := <-resultCh; result.StopReason != acp.StopCancelled {
		t.Fatalf("stop reason = %q", result.StopReason)
	}
	if fake.CancelCount() != 1 {
		t.Fatalf("cancel count = %d", fake.CancelCount())
	}
}

func TestUnknownAgentRequestGetsMethodNotFound(t *testing.T) {
	u := &updates{}
	_, fake := newAgent(t, handlerWith(u))
	err := fake.Call(context.Background(), "bogus/method", nil, nil)
	var rpcErr *acp.RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("error = %v", err)
	}
	if rpcErr.Code != acp.CodeMethodNotFound {
		t.Fatalf("code = %d", rpcErr.Code)
	}
}

func TestFileSystemRoundTrip(t *testing.T) {
	u := &updates{}
	agent, fake := newAgent(t, acp.ClientHandlers{
		Update: u.SessionUpdate,
		Read: func(_ context.Context, req acp.ReadTextFileParams) (acp.ReadTextFileResult, error) {
			return acp.ReadTextFileResult{Content: "content of " + req.Path}, nil
		},
		Write: func(_ context.Context, req acp.WriteTextFileParams) error {
			return nil
		},
	})
	ctx := context.Background()
	if _, err := agent.Initialize(ctx, acp.InitializeParams{}); err != nil {
		t.Fatal(err)
	}
	var read acp.ReadTextFileResult
	if err := fake.Call(ctx, acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: "s", Path: "a.txt"}, &read); err != nil {
		t.Fatal(err)
	}
	if read.Content != "content of a.txt" {
		t.Fatalf("content = %q", read.Content)
	}
	if err := fake.Call(ctx, acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: "s", Path: "a.txt", Content: "x"}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestCloseSessionRecorded(t *testing.T) {
	u := &updates{}
	agent, fake := newAgent(t, handlerWith(u))
	ctx := context.Background()
	if _, err := agent.Initialize(ctx, acp.InitializeParams{}); err != nil {
		t.Fatal(err)
	}
	session, err := agent.NewSession(ctx, acp.NewSessionParams{Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.CloseSession(ctx, session.SessionID); err != nil {
		t.Fatal(err)
	}
	if !fake.HasCall(acp.MethodSessionClose) {
		t.Fatal("session/close not sent")
	}
}

func TestAgentResumeSession(t *testing.T) {
	u := &updates{}
	agent, fake := newAgent(t, handlerWith(u))
	ctx := context.Background()
	if _, err := agent.Initialize(ctx, acp.InitializeParams{}); err != nil {
		t.Fatal(err)
	}
	created, err := agent.NewSession(ctx, acp.NewSessionParams{Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := agent.ResumeSession(ctx, acp.ResumeSessionParams{SessionID: created.SessionID, Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Models == nil || resumed.Models.CurrentModelID != created.Models.CurrentModelID {
		t.Fatalf("resumed models = %+v", resumed.Models)
	}
	if resumed.Modes == nil || resumed.Modes.CurrentModeID != created.Modes.CurrentModeID {
		t.Fatalf("resumed modes = %+v", resumed.Modes)
	}
	if len(resumed.ConfigOptions) == 0 {
		t.Fatal("resumed config options are empty")
	}
	resumes := fake.Resumes()
	if len(resumes) != 1 || resumes[0].SessionID != created.SessionID || resumes[0].Cwd != "/tmp/work" {
		t.Fatalf("resumes = %+v", resumes)
	}
	if resumes[0].McpServers == nil {
		t.Fatal("resume must send an empty mcpServers list")
	}
	fake.SetScript(testkit.Script{MessageChunks: []string{"continued"}})
	if _, err := agent.Prompt(ctx, acp.PromptParams{SessionID: created.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("hi")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.ResumeSession(ctx, acp.ResumeSessionParams{SessionID: "session-missing"}); err == nil {
		t.Fatal("resuming an unknown session must fail")
	}
}

func TestAgentResumeSessionDisabled(t *testing.T) {
	u := &updates{}
	agent, fake := newAgent(t, handlerWith(u))
	fake.DisableResume()
	ctx := context.Background()
	info, err := agent.Initialize(ctx, acp.InitializeParams{})
	if err != nil {
		t.Fatal(err)
	}
	if info.AgentCapabilities.CanResume() {
		t.Fatal("resume must not be advertised when disabled")
	}
	session, err := agent.NewSession(ctx, acp.NewSessionParams{Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.ResumeSession(ctx, acp.ResumeSessionParams{SessionID: session.SessionID}); err == nil {
		t.Fatal("resume must fail when disabled")
	}
}

func TestSteeringRequestUnsupportedWithoutHandler(t *testing.T) {
	u := &updates{}
	_, fake := newAgent(t, handlerWith(u))
	var result acp.TakeSteeringResult
	err := fake.Call(context.Background(), acp.MethodTakeSteering, acp.TakeSteeringParams{SessionID: "s"}, &result)
	var rpcErr *acp.RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("error = %v", err)
	}
	if rpcErr.Code != acp.CodeMethodNotFound {
		t.Fatalf("code = %d", rpcErr.Code)
	}
}

func TestSteeringRequestReturnsMessages(t *testing.T) {
	var gotSession string
	_, fake := newAgent(t, acp.ClientHandlers{
		Steering: func(_ context.Context, req acp.TakeSteeringParams) (acp.TakeSteeringResult, error) {
			gotSession = req.SessionID
			return acp.TakeSteeringResult{Messages: []string{"steer A"}}, nil
		},
	})
	var result acp.TakeSteeringResult
	if err := fake.Call(context.Background(), acp.MethodTakeSteering, acp.TakeSteeringParams{SessionID: "session-7"}, &result); err != nil {
		t.Fatal(err)
	}
	if gotSession != "session-7" {
		t.Fatalf("session = %q, want session-7", gotSession)
	}
	if !slices.Equal(result.Messages, []string{"steer A"}) {
		t.Fatalf("messages = %q", result.Messages)
	}
}

func TestSteeringRequestMapsRPCError(t *testing.T) {
	_, fake := newAgent(t, acp.ClientHandlers{
		Steering: func(context.Context, acp.TakeSteeringParams) (acp.TakeSteeringResult, error) {
			return acp.TakeSteeringResult{}, &acp.RPCError{Code: acp.CodeCancelled, Message: "stopped"}
		},
	})
	var result acp.TakeSteeringResult
	err := fake.Call(context.Background(), acp.MethodTakeSteering, acp.TakeSteeringParams{SessionID: "s"}, &result)
	var rpcErr *acp.RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("error = %v", err)
	}
	if rpcErr.Code != acp.CodeCancelled || rpcErr.Message != "stopped" {
		t.Fatalf("rpc error = %+v", rpcErr)
	}
}

func TestFlagsIncludeAgentProfile(t *testing.T) {
	cfg := acp.Config{
		AddDirs:   []string{"/tmp/one"},
		Agent:     "endmin",
		GeminiDir: "/tmp/agent/agy/gemini",
		LogFile:   "/tmp/agent/agy/logs/acp-run.log",
	}
	want := "acp --add-dir /tmp/one --agent endmin --gemini-dir /tmp/agent/agy/gemini --log-file /tmp/agent/agy/logs/acp-run.log"
	if got := strings.Join(cfg.Flags(), " "); got != want {
		t.Fatalf("flags = %q, want %q", got, want)
	}
	plain := acp.Config{}
	if got := strings.Join(plain.Flags(), " "); got != "acp" {
		t.Fatalf("empty flags = %q", got)
	}
}

func TestSpawnRejectsRelativePaths(t *testing.T) {
	tests := []struct {
		name string
		cfg  acp.Config
	}{
		{"gemini dir", acp.Config{GeminiDir: "relative/gemini"}},
		{"log file", acp.Config{LogFile: "logs/acp.log"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			starter := func(context.Context, acp.Config, []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
				t.Fatal("starter must not be called")
				return nil, nil, nil, nil
			}
			tt.cfg.Starter = starter
			if _, err := acp.Spawn(context.Background(), tt.cfg); !errors.Is(err, acp.ErrRelativePath) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestNewSessionMetaCarriesSystemPrompt(t *testing.T) {
	params := acp.NewSessionParams{
		Cwd: "/tmp/work",
		Meta: &acp.SessionMeta{Antigravity: &acp.AntigravityMeta{
			SystemPrompt: &acp.SystemPromptMeta{Append: "be brief"},
		}},
	}
	data, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	want := `"_meta":{"antigravity":{"systemPrompt":{"append":"be brief"}}}`
	if !strings.Contains(string(data), want) {
		t.Fatalf("json = %s", data)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded["systemPrompt"]; ok {
		t.Fatalf("json has a top-level systemPrompt: %s", data)
	}
	empty, err := json.Marshal(acp.NewSessionParams{Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(empty), "_meta") {
		t.Fatalf("json = %s", empty)
	}
}

func TestAgentCapabilitiesSystemPromptAppend(t *testing.T) {
	tests := []struct {
		name string
		meta string
		want bool
	}{
		{"advertised", `{"antigravity":{"tier":true,"systemPrompt":{"append":true}}}`, true},
		{"string append", `{"antigravity":{"systemPrompt":{"append":"yes"}}}`, true},
		{"disabled", `{"antigravity":{"systemPrompt":{"append":false}}}`, false},
		{"missing append", `{"antigravity":{"systemPrompt":{}}}`, false},
		{"missing system prompt", `{"antigravity":{"tier":true}}`, false},
		{"missing antigravity", `{}`, false},
		{"empty", ``, false},
		{"invalid", `not json`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			caps := acp.AgentCapabilities{Meta: json.RawMessage(tt.meta)}
			if got := caps.SystemPromptAppend(); got != tt.want {
				t.Fatalf("SystemPromptAppend() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestInitializeSendsProtocolVersion(t *testing.T) {
	host := testkit.NewACPHost()
	process, err := acp.Spawn(context.Background(), acp.Config{
		Starter: host.Starter(),
		Handler: acp.ClientHandlers{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := process.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if _, err := process.Agent.Initialize(context.Background(), acp.InitializeParams{}); err != nil {
		t.Fatal(err)
	}
	params := host.Fake().InitializeParams()
	if params.ProtocolVersion != 1 {
		t.Fatalf("protocol version = %d, want 1", params.ProtocolVersion)
	}
	if params.ClientCapabilities.FS == nil || !params.ClientCapabilities.FS.ReadTextFile {
		t.Fatalf("capabilities = %+v", params.ClientCapabilities)
	}
}

func TestUsageUpdateMetaRoundTrip(t *testing.T) {
	raw := []byte(`{"sessionUpdate":"usage_update","used":16,"size":0,"_meta":{"promptTokens":11,"completionTokens":5}}`)
	var update acp.SessionUpdate
	if err := json.Unmarshal(raw, &update); err != nil {
		t.Fatal(err)
	}
	usage, ok := update.Usage()
	if !ok {
		t.Fatal("usage update did not decode")
	}
	if usage.Used != 16 || usage.Size != 0 || usage.Meta == nil || usage.Meta.PromptTokens != 11 || usage.Meta.CompletionTokens != 5 {
		t.Fatalf("usage = %+v", usage)
	}
	encoded, err := json.Marshal(usage)
	if err != nil {
		t.Fatal(err)
	}
	var decoded acp.UsageUpdate
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Used != usage.Used || decoded.Size != usage.Size || decoded.Meta == nil || *decoded.Meta != *usage.Meta {
		t.Fatalf("decoded usage = %+v, want %+v", decoded, usage)
	}
}

func TestCanResume(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		set  bool
		want bool
	}{
		{name: "absent"},
		{name: "null", raw: "null", set: true},
		{name: "spaced null", raw: " null ", set: true},
		{name: "empty object", raw: "{}", set: true, want: true},
		{name: "object", raw: `{"maxBytes":1}`, set: true, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			caps := acp.AgentCapabilities{}
			if tt.set {
				caps.SessionCapabilities.Resume = json.RawMessage(tt.raw)
			}
			if got := caps.CanResume(); got != tt.want {
				t.Fatalf("CanResume = %v, want %v", got, tt.want)
			}
		})
	}
}
