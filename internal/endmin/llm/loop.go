package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

const (
	DefaultMaxTurns  = 50
	maxToolTextBytes = 64 << 10
)

var (
	ErrNoClient         = errors.New("llm: the loop has no client")
	ErrUnknownStage     = errors.New("llm: unknown pipeline stage")
	ErrUnknownTool      = errors.New("llm: the model called an unknown tool")
	ErrNoSubmission     = errors.New("llm: the model returned no submission")
	ErrMaxTurns         = errors.New("llm: the model used every turn without a submission")
	ErrPathEscape       = errors.New("llm: the path escapes the workspace")
	ErrNoWorkspace      = errors.New("llm: the workspace directory does not exist")
	ErrUnknownBuiltin   = errors.New("llm: unknown built-in tool")
	ErrToolNotPermitted = errors.New("tool not permitted in this stage")
)

type Tool struct {
	ToolSpec
	Run func(ctx context.Context, args json.RawMessage) (string, error)
}

type Gate func(ctx context.Context, call ToolCall) error

func AllowAll(context.Context, ToolCall) error {
	return nil
}

type Loop struct {
	Client       *Client
	Model        ports.ModelRef
	Stage        pipeline.StageID
	SystemPrompt string
	Prompt       string
	Workspace    string
	Mount        *Mount
	Tools        []Tool
	Builtins     []string
	Env          []string
	Gate         Gate
	ShellGuard   string
	OnTool       func(name, arguments string)
	MaxTurns     int
	MaxTokens    int
	Deadline     time.Duration
}

func (l *Loop) Run(ctx context.Context) (pipeline.Output, error) {
	if ctx == nil {
		return pipeline.Output{}, ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return pipeline.Output{}, err
	}
	if l.Client == nil {
		return pipeline.Output{}, ErrNoClient
	}
	if strings.TrimSpace(l.Model.Provider) == "" || strings.TrimSpace(l.Model.ID) == "" {
		return pipeline.Output{}, fmt.Errorf("%w: the model reference is incomplete", ErrInvalidRequest)
	}
	schema, ok := pipeline.Lookup(l.Stage)
	if !ok {
		return pipeline.Output{}, fmt.Errorf("%w: %q", ErrUnknownStage, l.Stage)
	}
	workspace, err := newWorkspace(l.Workspace)
	if err != nil {
		return pipeline.Output{}, err
	}
	workspace = workspace.withMount(l.Mount)
	workspace.guard = l.ShellGuard
	workspace.env = l.Env
	if l.Deadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, l.Deadline)
		defer cancel()
	}
	tools, err := l.assemble(workspace)
	if err != nil {
		return pipeline.Output{}, err
	}
	tools = append(tools, submitTool(schema))
	index := make(map[string]Tool, len(tools))
	specs := make([]ToolSpec, 0, len(tools))
	for _, tool := range tools {
		index[tool.Name] = tool
		specs = append(specs, tool.ToolSpec)
	}
	maxTurns := l.MaxTurns
	if maxTurns <= 0 {
		maxTurns = DefaultMaxTurns
	}
	messages := make([]Message, 0, 8)
	if strings.TrimSpace(l.SystemPrompt) != "" {
		messages = append(messages, Message{Role: "system", Content: l.SystemPrompt})
	}
	messages = append(messages, Message{Role: "user", Content: l.Prompt})
	repairs := 0
	for turn := 0; turn < maxTurns; turn++ {
		response, err := l.call(ctx, messages, specs, nil)
		if err != nil {
			return pipeline.Output{}, err
		}
		normalizeCalls(response.ToolCalls)
		messages = append(messages, assistantMessage(response))
		if len(response.ToolCalls) == 0 {
			messages = append(messages, submitNudge())
			forced, err := l.call(ctx, messages, specs, &ToolChoice{Type: "function", Name: SubmitToolName})
			if err != nil {
				return pipeline.Output{}, err
			}
			if len(forced.ToolCalls) == 0 {
				return pipeline.Output{}, ErrNoSubmission
			}
			normalizeCalls(forced.ToolCalls)
			response = forced
			messages = append(messages, assistantMessage(response))
		}
		for _, call := range response.ToolCalls {
			output, done, text, err := l.runCall(ctx, index, schema, call, &repairs)
			if err != nil {
				return pipeline.Output{}, err
			}
			if done {
				return output, nil
			}
			messages = append(messages, Message{Role: "tool", ToolCallID: call.ID, Content: text})
		}
	}
	messages = append(messages, submitNudge())
	forced, err := l.call(ctx, messages, specs, &ToolChoice{Type: "function", Name: SubmitToolName})
	if err != nil {
		return pipeline.Output{}, err
	}
	normalizeCalls(forced.ToolCalls)
	for _, call := range forced.ToolCalls {
		if call.Name != SubmitToolName {
			continue
		}
		output, done, _, err := l.runCall(ctx, index, schema, call, &repairs)
		if err != nil {
			return pipeline.Output{}, err
		}
		if done {
			return output, nil
		}
	}
	return pipeline.Output{}, ErrMaxTurns
}

func submitNudge() Message {
	return Message{
		Role:    "user",
		Content: fmt.Sprintf("You must now call the %s tool with your final answer. Do not reply in prose.", SubmitToolName),
	}
}

func (l *Loop) assemble(workspace workspace) ([]Tool, error) {
	tools := slices.Clone(l.Tools)
	if l.Builtins == nil {
		return append(tools, builtinTools(workspace)...), nil
	}
	available := builtinTools(workspace)
	index := make(map[string]Tool, len(available))
	for _, tool := range available {
		index[tool.Name] = tool
	}
	for _, name := range l.Builtins {
		tool, ok := index[name]
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrUnknownBuiltin, name)
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

func (l *Loop) call(ctx context.Context, messages []Message, specs []ToolSpec, choice *ToolChoice) (ChatResponse, error) {
	if choice == nil {
		choice = &ToolChoice{Type: "auto"}
	}
	return l.Client.Complete(ctx, ChatRequest{
		Provider:   l.Model.Provider,
		Model:      l.Model.ID,
		Messages:   messages,
		Tools:      specs,
		ToolChoice: choice,
		MaxTokens:  l.MaxTokens,
	})
}

func (l *Loop) runCall(ctx context.Context, index map[string]Tool, schema pipeline.Schema, call ToolCall, repairs *int) (pipeline.Output, bool, string, error) {
	if call.Name == SubmitToolName {
		return l.submit(schema, call, repairs)
	}
	tool, ok := index[call.Name]
	if !ok {
		return pipeline.Output{}, false, toolText(fmt.Errorf("%w: %s", ErrUnknownTool, call.Name)), nil
	}
	if l.OnTool != nil {
		l.OnTool(call.Name, call.Arguments)
	}
	if call.Name == BashToolName {
		var parsed bashArgs
		if err := DecodeArgs(json.RawMessage(call.Arguments), &parsed); err == nil && strings.TrimSpace(parsed.Command) != "" {
			if notices, deny := ShellGuardCheck(l.ShellGuard, parsed.Command); deny {
				return pipeline.Output{}, false, toolText(errors.New(strings.Join(notices, "\n"))), nil
			}
		}
	}
	if gatedTool(call.Name) {
		if l.Gate == nil {
			return pipeline.Output{}, false, toolText(ErrToolNotPermitted), nil
		}
		if err := l.Gate(ctx, call); err != nil {
			return pipeline.Output{}, false, toolText(err), nil
		}
	}
	text, err := tool.Run(ctx, json.RawMessage(call.Arguments))
	if err != nil {
		return pipeline.Output{}, false, toolText(err), nil
	}
	return pipeline.Output{}, false, ClipToolText(text), nil
}

func (l *Loop) submit(schema pipeline.Schema, call ToolCall, repairs *int) (pipeline.Output, bool, string, error) {
	submission, err := decodeSubmission(json.RawMessage(call.Arguments))
	if err == nil {
		output := pipeline.Output{
			Stage:    l.Stage,
			Outcome:  pipeline.Outcome(strings.TrimSpace(submission.Outcome)),
			Markdown: submission.Markdown,
		}
		if violations := schema.Validate(output); len(violations) > 0 {
			err = &ViolationError{Violations: violations}
		} else {
			return output, true, "", nil
		}
	}
	if *repairs >= submitRepairs {
		return pipeline.Output{}, false, "", fmt.Errorf("%w: %w", pipeline.ErrInvalidOutput, err)
	}
	*repairs++
	return pipeline.Output{}, false, toolText(err) + " " + submitRepairHint(schema), nil
}

func assistantMessage(response ChatResponse) Message {
	return Message{
		Role:      "assistant",
		Content:   response.Content,
		ToolCalls: slices.Clone(response.ToolCalls),
	}
}

func normalizeCalls(calls []ToolCall) {
	for i := range calls {
		if calls[i].ID == "" {
			calls[i].ID = fmt.Sprintf("call_%d", i)
		}
	}
}

func gatedTool(name string) bool {
	return name == WriteToolName || name == EditToolName || name == EditFileToolName || name == BashToolName
}

func toolText(err error) string {
	if err == nil {
		return "error: the tool failed"
	}
	return "error: " + err.Error()
}

func ClipToolText(text string) string {
	if len(text) <= maxToolTextBytes {
		return text
	}
	return text[:maxToolTextBytes] + "\n[output truncated]"
}
