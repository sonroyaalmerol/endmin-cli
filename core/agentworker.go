package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	// agentWorkerPrefix starts the name of a worker's agent definition and of
	// its tool server. Both differ from the main session's: agy files the tool
	// descriptions of a server by name, for all its processes.
	agentWorkerPrefix = "endmin-"
	// agentWorkerPrompts bounds how often a worker that ended its turn without
	// a report is told to hand one in.
	agentWorkerPrompts = 3

	agentWorkerSubmit = "\n\nWhen you are done, call " + toolloop.SubmitToolName + " with your report. Text outside that call is not read."
	agentWorkerNudge  = "You ended your turn without a report. Call " + toolloop.SubmitToolName + " now with what you have."
)

// ErrAgentWorker says an agent worker could not be kept to the harness's tools.
var ErrAgentWorker = errors.New("workflow: the agent worker is not restricted to the harness's tools")

// workerRuntimes is a RuntimeManager that can start processes for workers.
type workerRuntimes interface {
	StartWorker(ctx context.Context, modelKey, cwd string, agentSpec agent.AgyAgentSpec) (RuntimeHandle, string, error)
}

// runAgentLoop is the session's adapter.AgentLoop. The worker's agent process
// has no tools of its own, so everything it reads comes through the loop's
// tools and their gate. When the process turns out to have more, because agy
// did not load the agent definition, the work is stopped.
func (h *Host) runAgentLoop(ctx context.Context, model string, loop *toolloop.Loop) (output spec.StageOutput, err error) {
	manager, ok := h.opts.Runtimes.(workerRuntimes)
	if !ok {
		return output, fmt.Errorf("%w: no agent process can be started for %s", ErrNoRuntime, model)
	}
	if loop.Deadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, loop.Deadline)
		defer cancel()
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)

	server, err := loop.Serve()
	if err != nil {
		return output, err
	}
	tools := toolloop.WithWaiting(ctx, server, WaitToolName, h.callBudgetValue())
	defer func() {
		stop(nil)
		tools.Close()
	}()
	name := agentWorkerPrefix + string(loop.Stage)
	socket, err := newBridge(ctx, h, name, tools)
	if err != nil {
		return output, err
	}
	closing := func(release func(context.Context) error) {
		stop(nil) // ends calls still running in the background
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultTimeout)
		defer cancel()
		if closeErr := release(closeCtx); closeErr != nil {
			h.log.Warn("workflow: stop an agent worker", "model", model, "error", closeErr)
		}
	}
	defer closing(socket.close)

	offered := tools.Tools()
	names := make([]string, 0, len(offered))
	for _, tool := range offered {
		names = append(names, tool.Name)
	}
	handle, wire, err := manager.StartWorker(ctx, model, loop.Workspace, agent.AgyAgentSpec{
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
	rt.SetGate(h.toModel)
	rt.SetPolicy(agentWorkerPolicy(name))

	events := rt.Subscribe()
	usageCtx := metrics.WithScope(h.metricsCtx(ctx), metrics.CallScope{Stage: string(loop.Stage), Operation: "agent_worker"})
	var watching sync.WaitGroup
	watching.Go(func() {
		for event := range events.Events() {
			if loop.OnAlive != nil {
				loop.OnAlive()
			}
			if event.Type == agent.EventUsage {
				h.recordWorkerUsage(usageCtx, model, event.Data)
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
		McpServers:   []acp.McpServer{socket.server()},
	})
	if err != nil {
		return output, err
	}
	if err := h.confirmRestricted(ctx, handle.Profile); err != nil {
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
		// A question is answered by what the agent says, also when it skips
		// the tool for handing it in: asking again would only cost it again.
		if text := strings.TrimSpace(session.LastAssistantText()); loop.Stage == spec.StageBrief && text != "" {
			return spec.StageOutput{Stage: loop.Stage, Outcome: spec.OutcomeAdvance, Markdown: text}, nil
		}
		prompt = agentWorkerNudge
	}
	return spec.StageOutput{}, toolloop.ErrNoSubmission
}

// describeTools spells out the arguments of every tool. agy gives its model the
// names only and keeps the schemas in files, which a worker has no tool to
// read, so it would have to guess.
func describeTools(tools []mcp.Tool) prompt.Text {
	var text base.TextBuffer
	for _, tool := range tools {
		text.Addf("\n- %s: %s\n  %s\n", tool.Name, base.OneLine(tool.Description), tool.InputSchema)
	}
	return toolsPrompt.With(map[string]any{"Tools": text.String()})
}

var (
	agentWorkerBody = prompt.New("core/agentWorkerBody", "You are a worker of the Endmin harness. The only tools that exist are those of the MCP server {{.Server}}; every native tool is off, so do not look for files, shells or resources any other way. "+
		"A call that takes long comes back with a job id: pass it to {{tool \"worker_wait\"}}. Work alone in this turn, without subagents or background tasks, and finish by calling {{tool \"submit_output\"}}.", "Server")
	toolsPrompt = prompt.New("core/tools", "## Tools\n\nUse exactly these argument names; the JSON schema of each tool's arguments follows its name.\n{{.Tools}}", "Tools")
)

// confirmRestricted checks agy's log for the sign that it runs its default
// agent, with every native tool, instead of the one it was told to. A log that
// cannot be read proves nothing, so it counts as a failure too.
func (h *Host) confirmRestricted(ctx context.Context, profile *agent.AgyProfile) error {
	if profile == nil {
		return fmt.Errorf("%w: its agent definition was not installed", ErrAgentWorker)
	}
	fell, err := h.pollFallback(ctx, profile, 0)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAgentWorker, err)
	}
	if fell {
		return fmt.Errorf("%w: %w", ErrAgentWorker, agent.ErrAgyAgentFallback)
	}
	return nil
}

// agentWorkerPolicy allows the calls to the worker's own tool server and
// nothing else. The tools guard themselves.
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
	if input, err := decodeInput(call.RawInput); err == nil {
		for _, key := range bridgeServerKeys {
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

// recordWorkerUsage emits the call record of an agent worker, whose tokens
// never pass through llm.Client.
func (h *Host) recordWorkerUsage(ctx context.Context, model string, data any) {
	usage, ok := data.(acp.UsageUpdate)
	if !ok || usage.Meta == nil || usage.Meta.PromptTokens+usage.Meta.CompletionTokens == 0 {
		return
	}
	h.metrics.RecordCall(ctx, h.usageCallRecord(model, usage))
}

// workerNativeTool says whether event is a call to one of agy's own tools.
func workerNativeTool(server string, event agent.Event) (string, bool) {
	call, ok := event.Data.(acp.ToolCallUpdate)
	if !ok || callsServer(server, call) {
		return "", false
	}
	return nativeAgyTool(call)
}

var _ workerRuntimes = (*runtimeManager)(nil)
