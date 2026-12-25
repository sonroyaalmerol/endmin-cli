package core

import (
	"context"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

const foreignCommandFmt = "/%s is not a command of the %s workflow; /%s ends it and gives the conversation back"

// WorkflowInfo is the workflow type a session runs, as EventWorkflowUpdate
// reports it.
type WorkflowInfo struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	// Stack is home and the workflows called on top of it, the one in
	// front last.
	Stack []StackFrame `json:"stack,omitempty"`
}

func (h *Host) emitWorkflow() {
	name := h.driver.TypeName()
	h.emit(EventWorkflowUpdate, h.SessionID(), WorkflowInfo{Name: name, Title: h.titleOf(name), Stack: h.stackFrames()})
}

func (h *Host) typeHasCommand(name string) bool {
	return slices.ContainsFunc(h.describe().Commands, func(c adapter.CommandSpec) bool { return c.Name == name })
}

// startTask begins the session's first message. Nothing is lost by moving
// now, so when another workflow type clearly fits better the session switches
// without asking and says why. A type with a run command starts a run; one
// without answers the message directly.
func (h *Host) startTask(ctx context.Context, text string, images []llm.Image) error {
	h.setRequest(text)
	h.emitUserImages(images)
	// The first session started before anyone could be asked; it has said
	// nothing yet, so starting again costs nothing.
	if h.guide.SettleTrust(ctx) {
		if _, err := h.NewSession(ctx, spec.NewSessionSpec{}); err != nil {
			return err
		}
	}
	skill := false
	if prompt, ok := h.guide.SkillPrompt(text); ok {
		text, skill = prompt, true
	}
	// Settled before the run store gets the text, while the source can still
	// be named.
	text = h.toModel.ToModel(ctx, modelio.Input{Source: "your message", Text: text})
	// A caller that chose a workflow starts it with the message as its task;
	// home gets the conversation back when it ends.
	// A workflow starts from text alone: a message with images is home's,
	// which sees them and starts the workflow itself.
	if !h.homeInFront() {
		wt, err := h.LookupType(h.driver.TypeName())
		if err != nil {
			return err
		}
		if !skill && len(images) == 0 {
			h.stack.log.Add(transcript.Item{Kind: transcript.Asked, Text: text})
			return h.launch(ctx, wt, adapter.Call{Workflow: wt.Name, Why: whyUser, Brief: adapter.Brief{Task: text}})
		}
		h.stack.mu.Lock()
		h.stack.frames = h.stack.frames[:1]
		h.stack.mu.Unlock()
		if err := h.carryOn(ctx, h.stack.top(), nil, nil, false); err != nil {
			return err
		}
	}
	h.recordInput(text)
	h.queue.RecordSent(text)
	return h.turnWith(ctx, text, images)
}

func (h *Host) titleOf(name string) string {
	if t, err := h.LookupType(name); err == nil && t.Title != "" {
		return t.Title
	}
	return name
}

// newDriver builds a session driver of type wt over this host. Its Finish hands back only while the run that call started is in front.
func (h *Host) newDriver(wt adapter.Type, call *adapter.Call) (adapter.Driver, error) {
	deps := h.deps()
	deps.Finish = func(f adapter.Finished) {
		h.handBack(f, func(top frame) bool { return top.call == call })
	}
	return wt.New(deps)
}

// deps are what a session of any type needs of this host.
func (h *Host) deps() adapter.Deps {
	return adapter.Deps{
		Host:           h,
		Runner:         h.opts.Runner,
		Doer:           h.opts.Doer,
		AgentDir:       h.opts.AgentDir,
		Models:         h.models,
		Secrets:        h.opts.Secrets,
		Guide:          h.guide.Guide,
		Setting:        h.opts.Setting,
		Env:            h.opts.Env,
		Registry:       h.opts.Registry,
		Memory:         h.memoryStore(),
		Vault:          h.vault,
		ToModel:        h.toModel,
		AgentLoop:      h.runAgentLoop,
		Metrics:        h.recorder(),
		TracerProvider: h.tracerProvider,
		Watch:          h.changes.Watch,
		Previews:       h.opts.Previews,
		GitHub:         h.opts.GitHub,
		Call:           h.callWorkflow,
		Finish:         h.workflowFinished,
		Events: func(kind string, data any) {
			h.recordWorkflowEvent(data)
			h.emit(agent.EventType(kind), h.SessionID(), data)
		},
		OnAccount: func(provider, from, to, reason string) {
			h.emit(EventAccountUpdate, h.SessionID(), AccountUpdate{Provider: provider, Account: to, From: from, Reason: reason})
		},
		Leases: leaseHost{h},
	}
}

// useType makes driver, of type wt, the one the session runs: its routing
// prompt starts new agent sessions and its tools are the ones offered. It
// returns the driver it replaced, nil the first time.
func (h *Host) useType(wt adapter.Type, driver adapter.Driver) adapter.Driver {
	system := wt.Prompt
	if h.opts.SystemPrompt != "" {
		// The operator's own system prompt replaces the type's.
		system = prompt.Content(h.opts.SystemPrompt)
	}
	sets := wt.ToolSets
	if sets == nil {
		sets = adapter.DescribedToolSets
	}
	description := wt.Describe(h.models())
	known, active := sets(description)
	h.tools.setSets(known, active)
	var parallel, readOnly []string
	for _, tool := range description.Tools {
		if tool.ExecutionMode == adapter.ExecutionParallel {
			parallel = append(parallel, tool.Name)
		}
		if tool.OnlyReads() {
			readOnly = append(readOnly, tool.Name)
		}
	}
	return h.driver.Swap(wt, system, driver, parallel, readOnly)
}
