package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/llm"
	"github.com/sonroyaalmerol/snry-agy/internal/web"
)

const (
	AskUserToolName = "ask_user"
	TodoToolName    = "todo"
)

var PassthroughToolNames = []string{AskUserToolName, web.FetchToolName, TodoToolName, web.WebSearchToolName}

type askUserArgs struct {
	Question string   `json:"question"`
	Options  []string `json:"options,omitempty"`
}

type todoItem struct {
	Title  string `json:"title"`
	Status string `json:"status"`
}

type todoArgs struct {
	Items []todoItem `json:"items"`
}

func passthroughKind(name string) string {
	switch name {
	case web.WebSearchToolName:
		return acp.ToolKindSearch
	case web.FetchToolName:
		return acp.ToolKindFetch
	}
	return acp.ToolKindThink
}

func newPassthrough(h *Host, client *web.Client) map[string]llm.Tool {
	tools := make(map[string]llm.Tool, len(PassthroughToolNames))
	for _, tool := range client.Tools() {
		tools[tool.Name] = tool
	}
	tools[AskUserToolName] = askUserTool(h)
	tools[TodoToolName] = todoTool(h)
	return tools
}

func askUserTool(h *Host) llm.Tool {
	return llm.Tool{
		ToolSpec: llm.ToolSpec{
			Name:        AskUserToolName,
			Description: "Ask the operator a question and wait for the answer. With options the operator picks one; without options the answer is free text.",
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["question"],"properties":{"question":{"type":"string"},"options":{"type":"array","items":{"type":"string"}}}}`),
		},
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var input askUserArgs
			if err := decodeToolArgs(args, &input); err != nil {
				return "", err
			}
			question := strings.TrimSpace(input.Question)
			if question == "" {
				return "", errors.New("ask_user: the question must not be empty")
			}
			if !h.HasUI() {
				return "", errors.New("ask_user: no operator UI is available; proceed on your own judgement")
			}
			kind := "editor"
			var answer uiAnswer
			var ok bool
			if len(input.Options) > 0 {
				kind = "select"
				options := append([]string(nil), input.Options...)
				answer, ok = h.requestUI(ctx, kind, func(id string) uiRequest {
					return uiRequest{RequestID: id, Kind: kind, Title: question, Options: options}
				})
			} else {
				answer, ok = h.requestUI(ctx, kind, func(id string) uiRequest {
					return uiRequest{RequestID: id, Kind: kind, Title: question, Content: ""}
				})
			}
			if ok && answer.ok {
				return answer.value, nil
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}
			return "", errors.New("ask_user: no answer from the operator")
		},
	}
}

func todoTool(h *Host) llm.Tool {
	return llm.Tool{
		ToolSpec: llm.ToolSpec{
			Name:        TodoToolName,
			Description: "Replace the operator-visible todo list. Each item has a title and a status of pending, in_progress or done.",
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["items"],"properties":{"items":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["title","status"],"properties":{"title":{"type":"string"},"status":{"type":"string","enum":["pending","in_progress","done"]}}}}}}`),
		},
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var input todoArgs
			if err := decodeToolArgs(args, &input); err != nil {
				return "", err
			}
			var lines []string
			for index, item := range input.Items {
				title := strings.TrimSpace(item.Title)
				if title == "" {
					return "", fmt.Errorf("todo: item %d has an empty title", index+1)
				}
				var marker string
				switch item.Status {
				case "done":
					marker = "x"
				case "in_progress":
					marker = "~"
				case "pending":
					marker = " "
				default:
					return "", fmt.Errorf("todo: item %d has an unknown status %q", index+1, item.Status)
				}
				lines = append(lines, "["+marker+"] "+title)
			}
			h.todoMu.Lock()
			h.todoItems = append([]todoItem(nil), input.Items...)
			h.todoMu.Unlock()
			h.SetWidget(TodoToolName, lines)
			if len(lines) == 0 {
				return "todo list cleared", nil
			}
			return strings.Join(lines, "\n"), nil
		},
	}
}

func (b *bridgeHandler) callPassthrough(ctx context.Context, name string, args json.RawMessage) (mwp.MCPResult, error) {
	host := b.host
	if host.toolKnown(name) && !host.toolActive(name) {
		return mwp.MCPResult{IsError: true, Text: fmt.Sprintf("%s: %s", ErrInactiveTool.Error(), name)}, nil
	}
	kind := passthroughKind(name)
	if host.stageForbids(kind) {
		return mwp.MCPResult{IsError: true, Text: fmt.Sprintf("%s: %s", ErrPolicyReject.Error(), kind)}, nil
	}
	input, err := decodeInput(args)
	if err != nil {
		return mwp.MCPResult{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
	}
	block, rewritten := host.engine.OnToolCall(ctx, mwp.ToolCallEvent{ToolName: name, Input: input})
	if block != nil && block.Block {
		return mwp.MCPResult{IsError: true, Text: block.Reason}, nil
	}
	params := args
	if rewritten != nil {
		encoded, err := json.Marshal(rewritten)
		if err != nil {
			return mwp.MCPResult{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
		}
		params = encoded
	}
	tool, ok := host.passthrough[name]
	if !ok {
		return mwp.MCPResult{IsError: true, Text: fmt.Sprintf("%s: %s", ErrUnknownTool.Error(), name)}, nil
	}
	text, err := tool.Run(ctx, params)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return mwp.MCPResult{}, ctxErr
		}
		return mwp.MCPResult{IsError: true, Text: err.Error()}, nil
	}
	return mwp.MCPResult{Text: text}, nil
}

func decodeToolArgs(args json.RawMessage, target any) error {
	trimmed := strings.TrimSpace(string(args))
	if trimmed == "" {
		trimmed = "{}"
	}
	decoder := json.NewDecoder(strings.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}
