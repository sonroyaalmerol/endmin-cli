package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/policy"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/telemetry"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/toolbridge"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	agentWorkerPrefix  = "endmin-"
	agentWorkerPrompts = 3

	agentWorkerSubmit = "\n\nWhen you are done, call " + toolloop.SubmitToolName + " with your report. Text outside that call is not read."
	agentWorkerNudge  = "You ended your turn without a report. Call " + toolloop.SubmitToolName + " now with what you have."
)

var ErrAgentWorker = errors.New("workflow: the agent worker is not restricted to the harness's tools")

var (
	agentWorkerBody = prompt.New("core/agentWorkerBody", "You are a worker of the Endmin harness. The only tools that exist are those of the MCP server {{.Server}}; every native tool is off, so do not look for files, shells or resources any other way. "+
		"A call that takes long comes back with a job id: pass it to {{tool \"worker_wait\"}}. Work alone in this turn, without subagents or background tasks, and finish by calling {{tool \"submit_output\"}}.", "Server")
	toolsPrompt = prompt.New("core/tools", "## Tools\n\nUse exactly these argument names; the JSON schema of each tool's arguments follows its name.\n{{.Tools}}", "Tools")
)

// RuntimeHandle is one started runtime together with the resources the host
// must release once the run ends. Profile and Cleanup are optional: providers
// without an agent profile leave them nil. Key names the runtime the manager
// started when it knows it, which lets a runtime started on the host's behalf
// (a default runtime) be filed under the key later model lookups use.
type RuntimeHandle struct {
	Runtime *agent.Runtime
	Profile *agent.AgyProfile
	Cleanup func()
	Key     string
}

type WorkerRuntimes interface {
	StartWorker(ctx context.Context, modelKey, cwd string, agentSpec agent.AgyAgentSpec) (RuntimeHandle, string, error)
}

type Worker struct {
	Runtimes       WorkerRuntimes
	AgentDir       string
	CallBudget     time.Duration
	CloseTimeout   time.Duration
	Log            *slog.Logger
	Gate           *modelio.Gate
	Bridge         func(ctx context.Context, name string, tools mcp.Handler) (*toolbridge.Bridge, error)
	MetricsContext func(ctx context.Context) context.Context
	Recorder       metrics.Recorder
	ModelRef       func(model string) (string, string)
	FellBack       func(ctx context.Context, profile *agent.AgyProfile) (bool, error)
}

func (w Worker) Run(ctx context.Context, model string, loop *toolloop.Loop) (output spec.StageOutput, err error) {
	if loop.Deadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = base.WithPatience(ctx, loop.Deadline)
		defer cancel()
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)

	loop.AgentDir = w.AgentDir
	server, err := loop.Serve()
	if err != nil {
		return output, err
	}
	tools := toolloop.WithWaiting(ctx, server, toolbridge.WaitToolName, w.CallBudget)
	defer func() {
		stop(nil)
		tools.Close()
		err = errors.Join(err, server.Close())
	}()
	name := agentWorkerPrefix + string(loop.Stage)
	socket, err := w.Bridge(ctx, name, tools)
	if err != nil {
		return output, err
	}
	closing := func(release func(context.Context) error) {
		stop(nil)
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), w.CloseTimeout)
		defer cancel()
		if closeErr := release(closeCtx); closeErr != nil {
			w.Log.Warn("workflow: stop an agent worker", "model", model, "error", closeErr)
		}
	}
	defer closing(socket.Close)

	offered := tools.Tools()
	names := make([]string, 0, len(offered))
	for _, tool := range offered {
		names = append(names, tool.Name)
	}
	handle, wire, err := w.Runtimes.StartWorker(ctx, model, loop.Workspace, agent.AgyAgentSpec{
		Name:        name,
		Description: "Endmin worker restricted to the tools the harness gives it.",
		Server:      name,
		Tools:       names,
		Body:        prompt.Join(agentWorkerBody.With(map[string]any{"Server": name}), describeTools(offered)),
	})
	if err != nil {
		return output, err
	}
	rt := handle.Runtime
	if handle.Cleanup != nil {
		defer handle.Cleanup()
	}
	defer closing(rt.Close)
	rt.SetGate(w.Gate)
	rt.SetPolicy(agentWorkerPolicy(name))

	events := rt.Subscribe()
	usageCtx := metrics.WithScope(w.MetricsContext(ctx), metrics.CallScope{Stage: string(loop.Stage), Operation: "agent_worker"})
	var watching sync.WaitGroup
	watching.Go(func() {
		said := workerSaid{emit: loop.OnEvent}
		defer said.flush()
		turn := telemetry.Turn{Started: time.Now()}
		for event := range events.Events() {
			if loop.OnAlive != nil {
				loop.OnAlive()
			}
			said.observe(event)
			if turn.FirstOut.IsZero() && telemetry.AgentOutput(event.Type) {
				turn.FirstOut = time.Now()
			}
			switch event.Type {
			case agent.EventTurnStart:
				turn = telemetry.Turn{Started: time.Now()}
			case agent.EventUsage:
				turn.Metered = w.recordUsage(usageCtx, model, event.Data) || turn.Metered
			case agent.EventTurnEnd:
				w.recordTurn(usageCtx, model, event.Data, turn)
				turn = telemetry.Turn{Started: time.Now()}
			}
			if tool, native := workerNativeTool(name, event); native {
				stop(fmt.Errorf("%w: it called %s", ErrAgentWorker, tool))
			}
		}
	})
	defer watching.Wait()
	defer events.Unsubscribe()

	session, err := rt.NewSession(ctx, agent.SessionOptions{
		Cwd:          loop.Workspace,
		SystemPrompt: loop.SystemPrompt,
		Model:        wire,
		Effort:       loop.Effort,
		McpServers:   []acp.McpServer{socket.Server()},
	})
	if err != nil {
		return output, err
	}
	if err := w.confirmRestricted(ctx, handle.Profile); err != nil {
		return output, err
	}
	prompt := loop.Prompt + agentWorkerSubmit
	for range agentWorkerPrompts {
		_, promptErr := session.Prompt(ctx, []acp.ContentBlock{acp.TextBlock(prompt)})
		output, done, err := server.Output()
		switch {
		case context.Cause(ctx) != nil:
			return spec.StageOutput{}, context.Cause(ctx)
		case done || err != nil:
			return output, err
		case promptErr != nil:
			return spec.StageOutput{}, promptErr
		}
		if message := session.ErrorMessage(); message != "" {
			return spec.StageOutput{}, errors.New(message)
		}
		if text := strings.TrimSpace(session.LastAssistantText()); loop.Stage == spec.StageBrief && text != "" {
			return spec.StageOutput{Stage: loop.Stage, Outcome: spec.OutcomeAdvance, Markdown: text}, nil
		}
		prompt = agentWorkerNudge
	}
	return spec.StageOutput{}, toolloop.ErrNoSubmission
}

// workerSaid turns an agent worker's streamed thinking and text into whole
// loop steps, as a worker on the API reports them.
type workerSaid struct {
	emit func(toolloop.LoopEvent)
	kind string
	// text is reused across steps, so a step costs only the string it emits.
	text []byte
}

func (w *workerSaid) observe(event agent.Event) {
	kind := ""
	switch event.Type {
	case agent.EventThoughtChunk:
		kind = toolloop.LoopThinking
	case agent.EventMessageChunk:
		kind = toolloop.LoopText
	case agent.EventToolCall, agent.EventToolCallUpdate, agent.EventTurnEnd:
		w.flush()
		return
	default:
		return
	}
	chunk, ok := event.Data.(agent.TextChunk)
	if !ok || chunk.Content.Type != "text" {
		return
	}
	if kind != w.kind {
		w.flush()
		w.kind = kind
	}
	w.text = append(w.text, chunk.Content.Text...)
}

func (w *workerSaid) flush() {
	if text := bytes.TrimSpace(w.text); len(text) > 0 && w.emit != nil {
		w.emit(toolloop.LoopEvent{Kind: w.kind, Text: string(text)})
	}
	w.text = w.text[:0]
	w.kind = ""
}

func describeTools(tools []mcp.Tool) prompt.Text {
	var text base.TextBuffer
	described := false
	for _, tool := range tools {
		if !tool.Meta.AlwaysLoad {
			text.Addf("\n- %s: %s\n  %s\n", tool.Name, base.OneLine(tool.Description), tool.InputSchema)
			described = true
		}
	}
	if !described {
		return prompt.Text{}
	}
	return toolsPrompt.With(map[string]any{"Tools": text.String()})
}

func (w Worker) confirmRestricted(ctx context.Context, profile *agent.AgyProfile) error {
	if profile == nil {
		return fmt.Errorf("%w: its agent definition was not installed", ErrAgentWorker)
	}
	fell, err := w.FellBack(ctx, profile)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAgentWorker, err)
	}
	if fell {
		return fmt.Errorf("%w: %w", ErrAgentWorker, agent.ErrAgyAgentFallback)
	}
	return nil
}

func agentWorkerPolicy(server string) agent.PermissionPolicy {
	return agent.PolicyFunc(func(_ context.Context, req agent.PermissionRequest) (agent.Decision, error) {
		call := req.Request.ToolCall
		if callsServer(server, call) || call.Kind == acp.ToolKindThink {
			return agent.Decision{Verdict: agent.VerdictAllow}, nil
		}
		return agent.Decision{Verdict: agent.VerdictReject, Reason: "a worker has only the tools of " + server}, nil
	})
}

func callsServer(server string, call acp.ToolCallUpdate) bool {
	if input, err := policy.DecodeInput(call.RawInput); err == nil {
		for _, key := range policy.BridgeServerKeys {
			if name, ok := input[key].(string); ok {
				return name == server
			}
		}
	}
	return slices.ContainsFunc([]string{call.Name, call.Title}, func(name string) bool {
		name = strings.TrimSpace(name)
		return strings.HasPrefix(name, "mcp__"+server+"__") || strings.HasPrefix(name, "mcp_"+server+"_") || strings.HasPrefix(name, server+"/")
	})
}

func (w Worker) recordUsage(ctx context.Context, model string, data any) bool {
	usage, ok := data.(acp.UsageUpdate)
	if !ok || usage.Meta == nil || usage.Meta.PromptTokens+usage.Meta.CompletionTokens == 0 {
		return false
	}
	provider, id := w.ModelRef(model)
	w.Recorder.RecordCall(ctx, telemetry.UsageRecord(provider, id, usage))
	return true
}

func (w Worker) recordTurn(ctx context.Context, model string, data any, turn telemetry.Turn) {
	end, ok := data.(agent.TurnEnd)
	if !ok || end.Usage == nil || turn.Metered {
		return
	}
	provider, id := w.ModelRef(model)
	if record, ok := telemetry.TurnRecord(provider, id, *end.Usage, turn); ok {
		w.Recorder.RecordCall(ctx, record)
	}
}

func workerNativeTool(server string, event agent.Event) (string, bool) {
	call, ok := event.Data.(acp.ToolCallUpdate)
	if !ok || callsServer(server, call) {
		return "", false
	}
	return policy.NativeAgyTool(call)
}
