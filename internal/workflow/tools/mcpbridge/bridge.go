// Package mcpbridge adapts external MCP tools into workflow toolkit tools.
package mcpbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp/external"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

var (
	ErrInvalidToolName = errors.New("mcpbridge: invalid tool name")
	ErrToolNotFound    = errors.New("mcpbridge: tool not found on server")
)

func Tools(ctx context.Context, mgr *external.Manager, allowed []string) ([]toolkit.Tool, error) {
	if len(allowed) == 0 {
		return nil, nil
	}
	if mgr == nil {
		return nil, errors.New("mcpbridge: MCP manager is required for external tools")
	}
	listed := make(map[string][]mcp.Tool)
	seen := make(map[string]bool, len(allowed))
	tools := make([]toolkit.Tool, 0, len(allowed))
	for _, name := range allowed {
		if seen[name] {
			continue
		}
		seen[name] = true
		server, toolName, ok := external.ParseToolName(name)
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrInvalidToolName, name)
		}
		specs, ok := listed[server]
		if !ok {
			loaded, err := mgr.ListTools(ctx, server)
			if err != nil {
				return nil, fmt.Errorf("mcpbridge: tool %q: %w", name, err)
			}
			specs = loaded
			listed[server] = specs
		}
		schema, ok := findTool(specs, toolName)
		if !ok {
			return nil, fmt.Errorf("%w: server %q has no tool %q", ErrToolNotFound, server, toolName)
		}
		tools = append(tools, bridge(mgr, name, server, toolName, schema))
	}
	return tools, nil
}

func findTool(specs []mcp.Tool, name string) (mcp.Tool, bool) {
	for _, spec := range specs {
		if spec.Name == name {
			return spec, true
		}
	}
	return mcp.Tool{}, false
}

func bridge(mgr *external.Manager, name, server, toolName string, schema mcp.Tool) toolkit.Tool {
	parameters := schema.InputSchema
	if !json.Valid(parameters) {
		parameters = json.RawMessage(`{"type":"object"}`)
	}
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name:          name,
			Label:         name,
			Description:   schema.Description,
			Parameters:    parameters,
			ExecutionMode: adapter.ExecutionSequential,
		},
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			result, err := mgr.CallTool(ctx, server, toolName, params)
			if err != nil {
				return adapter.ToolResult{}, err
			}
			return adapter.ToolResult{Text: result.Text, IsError: result.IsError, Images: result.Images}, nil
		},
	}
}
