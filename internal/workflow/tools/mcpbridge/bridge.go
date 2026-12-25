// Package mcpbridge adapts external MCP tools into workflow toolkit tools.
package mcpbridge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp/external"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const (
	maxToolNameLength = 64
	nameHashBytes     = 4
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
	exposed := make(map[string]bool, len(allowed))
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
		tools = append(tools, bridge(mgr, name, exposedName(name, server, toolName, exposed), server, toolName, schema))
	}
	return tools, nil
}

func exposedName(manifestName, server, toolName string, used map[string]bool) string {
	base := "mcp__" + sanitizeName(server) + "__" + sanitizeName(toolName)
	candidate := base
	if len(candidate) > maxToolNameLength {
		candidate = hashedName(base, manifestName)
	}
	for counter := 1; used[candidate]; counter++ {
		candidate = hashedName(base, fmt.Sprintf("%s#%d", manifestName, counter))
	}
	used[candidate] = true
	return candidate
}

func hashedName(base, seed string) string {
	sum := sha256.Sum256([]byte(seed))
	suffix := "_" + fmt.Sprintf("%x", sum[:nameHashBytes])
	keep := maxToolNameLength - len(suffix)
	if len(base) > keep {
		base = base[:keep]
	}
	return base + suffix
}

func sanitizeName(name string) string {
	b := []byte(name)
	for i, c := range b {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			continue
		}
		b[i] = '_'
	}
	return string(b)
}

func findTool(specs []mcp.Tool, name string) (mcp.Tool, bool) {
	for _, spec := range specs {
		if spec.Name == name {
			return spec, true
		}
	}
	return mcp.Tool{}, false
}

func bridge(mgr *external.Manager, label, exposed, server, toolName string, schema mcp.Tool) toolkit.Tool {
	parameters := schema.InputSchema
	if !json.Valid(parameters) {
		parameters = json.RawMessage(`{"type":"object"}`)
	}
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name:          exposed,
			Label:         label,
			Description:   prompt.Content(schema.Description),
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
