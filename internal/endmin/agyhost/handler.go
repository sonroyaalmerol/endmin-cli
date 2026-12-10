package agyhost

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/mcp"
)

const (
	InstructionsHeading = "Next stage instructions (follow now, in this conversation):"
	NoticesHeading      = "Workflow notices:"
	NoticeLineFmt       = "- [%s] %s"
	GuidelinesHeading   = "Guidelines:"
	GuidelineFmt        = "- %s"
	InvalidArgsFmt      = "invalid arguments: %v"
)

var exposedToolNames = []string{engine.ToolWorkflowStart, engine.ToolWorkflowControl, engine.ToolWorkflowHandoff, engine.ToolWorkflowRead, engine.ToolWorkflowLs, engine.ToolWorkflowGrep, engine.ToolWorkflowKnowledgeSearch, worker.ToolAgyWorkerName, worker.ToolImplementWorkerName}

type Executor interface {
	Commander
	Describe() engine.Description
	OnToolCall(ctx context.Context, ev engine.ToolCallEvent) (*workflow.Block, map[string]any)
	Execute(ctx context.Context, tool, callID string, params json.RawMessage, onUpdate engine.Update) (engine.ToolResult, error)
}

type Handler struct {
	host  *Host
	eng   Executor
	tools []mcp.Tool
}

func NewHandler(host *Host, eng Executor) *Handler {
	return &Handler{host: host, eng: eng, tools: exposedToolList(eng.Describe())}
}

func exposedToolList(desc engine.Description) []mcp.Tool {
	wanted := make(map[string]bool, len(exposedToolNames))
	for _, name := range exposedToolNames {
		wanted[name] = true
	}
	tools := make([]mcp.Tool, 0, len(desc.Tools))
	for _, spec := range desc.Tools {
		if !wanted[spec.Name] {
			continue
		}
		tools = append(tools, mcp.Tool{Name: spec.Name, Description: toolDescription(spec), InputSchema: spec.Parameters})
	}
	return tools
}

func toolDescription(spec engine.ToolSpec) string {
	parts := []string{spec.Description}
	if spec.PromptSnippet != "" {
		parts = append(parts, spec.PromptSnippet)
	}
	if len(spec.PromptGuidelines) > 0 {
		lines := make([]string, 0, len(spec.PromptGuidelines)+1)
		lines = append(lines, GuidelinesHeading)
		for _, guideline := range spec.PromptGuidelines {
			lines = append(lines, fmt.Sprintf(GuidelineFmt, guideline))
		}
		parts = append(parts, strings.Join(lines, "\n"))
	}
	return strings.Join(parts, "\n\n")
}

func (h *Handler) Tools() []mcp.Tool {
	return slices.Clone(h.tools)
}

func (h *Handler) Call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (mcp.Result, error) {
	if !slices.Contains(exposedToolNames, name) {
		return mcp.Result{}, fmt.Errorf(engine.ErrUnknownToolFmt, name)
	}
	input, err := decodeInput(args)
	if err != nil {
		return mcp.Result{IsError: true, Text: fmt.Sprintf(InvalidArgsFmt, err)}, nil
	}
	block, rewritten := h.eng.OnToolCall(ctx, engine.ToolCallEvent{ToolName: name, Input: input})
	if block != nil {
		return mcp.Result{IsError: true, Text: block.Reason}, nil
	}
	params := args
	if rewritten != nil {
		if params, err = json.Marshal(rewritten); err != nil {
			return mcp.Result{IsError: true, Text: fmt.Sprintf(InvalidArgsFmt, err)}, nil
		}
	}
	if progress == nil {
		progress = func(string) {}
	}
	res, err := h.eng.Execute(ctx, name, h.host.NewID(), params, progress)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return mcp.Result{}, ctxErr
		}
		return mcp.Result{IsError: true, Text: err.Error()}, nil
	}
	text := res.Text
	if res.Terminate || h.host.Pending() > 0 {
		instructions, notices := h.host.Drain(ctx, h.eng)
		text = composeResult(text, notices, instructions)
	} else if notices := h.host.TakeNotices(); len(notices) > 0 {
		text = composeResult(text, notices, nil)
	}
	return mcp.Result{Text: text, IsError: res.IsError}, nil
}

func decodeInput(args json.RawMessage) (map[string]any, error) {
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return map[string]any{}, nil
	}
	var input map[string]any
	if err := json.Unmarshal(trimmed, &input); err != nil {
		return nil, err
	}
	return input, nil
}

func composeResult(text string, notices []Notice, instructions []string) string {
	parts := make([]string, 0, 3)
	if text != "" {
		parts = append(parts, text)
	}
	if len(notices) > 0 {
		lines := make([]string, 0, len(notices)+1)
		lines = append(lines, NoticesHeading)
		for _, notice := range notices {
			lines = append(lines, fmt.Sprintf(NoticeLineFmt, notice.Level, notice.Message))
		}
		parts = append(parts, strings.Join(lines, "\n"))
	}
	if len(instructions) > 0 {
		parts = append(parts, InstructionsHeading+"\n\n"+strings.Join(instructions, "\n\n"))
	}
	return strings.Join(parts, "\n\n")
}
