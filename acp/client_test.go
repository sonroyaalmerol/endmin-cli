package acp_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/internal/acptest"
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

func waitFor(t *testing.T, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !fn() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func newAgent(t *testing.T, handler acp.ClientHandler) (*acp.Agent, *acptest.Fake) {
	t.Helper()
	conn, fake := acptest.NewPair()
	t.Cleanup(func() { conn.Close() })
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
	fake.SetScript(acptest.Script{MessageChunks: []string{"hello", " world"}})
	prompted, err := agent.Prompt(ctx, acp.PromptParams{SessionID: session.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	if prompted.StopReason != acp.StopEndTurn {
		t.Fatalf("stop reason = %q", prompted.StopReason)
	}
	waitFor(t, "update notifications", func() bool {
		u.mu.Lock()
		defer u.mu.Unlock()
		return len(u.texts) == 2
	})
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
	fake.SetScript(acptest.Script{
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
	fake.SetScript(acptest.Script{Delay: 10 * time.Second, MessageChunks: []string{"working"}})
	resultCh := make(chan acp.PromptResult, 1)
	errCh := make(chan error, 1)
	go func() {
		result, err := agent.Prompt(ctx, acp.PromptParams{SessionID: session.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("long")}})
		resultCh <- result
		errCh <- err
	}()
	waitFor(t, "active prompt", func() bool { return fake.ActivePrompts() == 1 })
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
