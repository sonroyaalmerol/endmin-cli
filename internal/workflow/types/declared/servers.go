package declared

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp/external"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/manifest"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/mcpbridge"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const (
	approve = "Approve"
	reject  = "Reject"

	approveFmt    = "%s calls %s with %s. Allow it?"
	errRejected   = "the user did not allow this call; do not try it again, work without it or ask what to do instead"
	errNoApprover = "this tool needs the user's approval, and no user can be asked here"
)

// servers are the MCP servers a session uses.
type servers struct {
	manager *external.Manager
	tools   []toolkit.Tool
}

func (s *servers) close() error {
	if s.manager == nil {
		return nil
	}
	return s.manager.Close()
}

// serverTools stand for the tools of MCP servers where none is connected.
func serverTools(m *manifest.Manifest) []toolkit.Tool {
	names := serverToolNames(m)
	exposed := mcpbridge.Exposed(names)
	tools := make([]toolkit.Tool, len(names))
	for i, name := range names {
		tools[i] = toolkit.Tool{Spec: adapter.ToolSpec{Name: exposed[name], Label: name, Parameters: json.RawMessage(`{"type":"object"}`)}}
	}
	return tools
}

// connect starts the MCP servers a workflow lists tools of.
func connect(m *manifest.Manifest, deps adapter.Deps) (*servers, error) {
	names := serverToolNames(m)
	if len(names) == 0 {
		return &servers{}, nil
	}
	cfg, err := mcpbridge.Config(deps.AgentDir, cwdOf(deps)())
	if err != nil {
		return nil, err
	}
	s := &servers{manager: external.NewManager(cfg)}
	// Each request has the time limit its server sets.
	if s.tools, err = mcpbridge.Tools(context.Background(), s.manager, names); err != nil {
		return nil, errors.Join(err, s.close())
	}
	for i, tool := range s.tools {
		server, _, _ := external.ParseToolName(tool.Spec.Label)
		if !cfg.MCPServers[server].BypassApproval {
			s.tools[i].Run = asking(m.Document.Title, tool, deps)
		}
	}
	return s, nil
}

// asking has the user allow each call of a tool.
func asking(title string, tool toolkit.Tool, deps adapter.Deps) func(context.Context, json.RawMessage, adapter.Update) (adapter.ToolResult, error) {
	return func(ctx context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
		if deps.Host == nil {
			return toolkit.Fail(errNoApprover), nil
		}
		answer, ok := deps.Host.Select(ctx, fmt.Sprintf(approveFmt, title, tool.Spec.Label, params), []string{approve, reject})
		if err := ctx.Err(); err != nil {
			return adapter.ToolResult{}, err
		}
		if !ok || answer != approve {
			return toolkit.Fail(errRejected), nil
		}
		return tool.Run(ctx, params, update)
	}
}

// CheckServers says which listed tools of MCP servers the configuration lacks
// or does not allow. It connects to none.
func CheckServers(m *manifest.Manifest, load func() (external.Config, error)) error {
	names := serverToolNames(m)
	if len(names) == 0 {
		return nil
	}
	cfg, err := load()
	if err != nil {
		return err
	}
	for _, name := range names {
		server, tool, _ := external.ParseToolName(name)
		settings, ok := cfg.MCPServers[server]
		if !ok {
			return fmt.Errorf("tool %q: %w: %q", name, external.ErrServerNotFound, server)
		}
		if len(settings.AllowTools) > 0 && !slices.Contains(settings.AllowTools, tool) {
			return fmt.Errorf("tool %q: %w: %q", name, external.ErrToolNotAllowed, tool)
		}
	}
	return nil
}
