package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/pathguard"
)

const (
	agentDescription = "Endmin harness agent restricted to the workflow bridge tools."
	agentBody        = "The Endmin harness drives this session. Only the `mcp_workflow_*` tools exist. Workspace tools: read, ls, grep, find, edit, write and bash operate inside the workspace. Passthrough tools: web_search and fetch_content reach the web, ask_user asks the operator, and todo tracks the visible step list. The remaining tools drive the workflow. Map native names to the bridge: read_file to read, write_file to write, edit_file to edit, run_command to bash, search_web to web_search, ask_question to ask_user, and update_steps or manage_task to todo. Subagents, scheduling, messaging, workflows and image generation are unavailable, and native tools are unavailable."
)

var WorkspaceToolNames = []string{
	llm.ReadToolName,
	llm.ListToolName,
	llm.GrepToolName,
	llm.FindToolName,
	llm.EditToolName,
	llm.WriteToolName,
	llm.BashToolName,
}

func BridgeToolNames() []string {
	names := append(endmin.ExposedToolNames(), WorkspaceToolNames...)
	names = append(names, PassthroughToolNames...)
	slices.Sort(names)
	return slices.Compact(names)
}

func AgentSpec() agyagent.Spec {
	return agyagent.Spec{
		Name:        agyagent.AgentName,
		Description: agentDescription,
		Server:      BridgeServerURL,
		Tools:       BridgeToolNames(),
		Body:        agentBody,
	}
}

type workspaceSet struct {
	root  string
	tools []llm.Tool
	index map[string]llm.Tool
}

func newWorkspaceSets(log *slog.Logger, cwd, agentDir string, addDirs []string, guard string) []workspaceSet {
	agentRoot := pathguard.ResolveLenient(agentDir)
	roots := append([]string{cwd}, pathguard.NormalizeDirs(addDirs)...)
	seen := make(map[string]bool, len(roots))
	sets := make([]workspaceSet, 0, len(roots))
	for _, root := range roots {
		resolved := pathguard.ResolveLenient(root)
		if seen[resolved] {
			continue
		}
		seen[resolved] = true
		if pathguard.Within(agentRoot, resolved) {
			log.Debug("workflow: skipping a workspace root inside the agent directory", "root", root)
			continue
		}
		tools, err := llm.WorkspaceTools(resolved, llm.WithShellGuard(guard))
		if err != nil {
			log.Warn("workflow: workspace tools", "root", root, "error", err)
			continue
		}
		set := workspaceSet{root: resolved, tools: tools, index: make(map[string]llm.Tool, len(tools))}
		for _, tool := range tools {
			set.index[tool.Name] = tool
		}
		sets = append(sets, set)
	}
	return sets
}

func (h *Host) cwdWorkspace() (workspaceSet, bool) {
	root := pathguard.ResolveLenient(h.opts.Cwd)
	for _, set := range h.workspaces {
		if set.root == root {
			return set, true
		}
	}
	return workspaceSet{}, false
}

func (h *Host) workspaceFor(input map[string]any) (workspaceSet, error) {
	set, ok := h.cwdWorkspace()
	if !ok {
		return workspaceSet{}, llm.ErrNoWorkspace
	}
	path := inputPath(input)
	if path == "" {
		return set, nil
	}
	target := path
	if !filepath.IsAbs(target) {
		target = filepath.Join(set.root, target)
	}
	absolute, err := filepath.Abs(target)
	if err != nil {
		return workspaceSet{}, fmt.Errorf("%w: %s", llm.ErrPathEscape, path)
	}
	resolved := pathguard.ResolveLenient(absolute)
	if h.agentRoot != "" && pathguard.Within(h.agentRoot, resolved) {
		return workspaceSet{}, fmt.Errorf("%w: %s; use workflow_read", ErrAgentDirPath, path)
	}
	for _, candidate := range h.workspaces {
		if pathguard.Within(candidate.root, resolved) {
			return candidate, nil
		}
	}
	return workspaceSet{}, fmt.Errorf("%w: %s", llm.ErrPathEscape, path)
}

func workspaceParams(input map[string]any, root string) map[string]any {
	params := make(map[string]any, len(input))
	for key, value := range input {
		params[key] = value
	}
	for _, key := range inputPathKeys {
		value, ok := params[key].(string)
		if !ok || value == "" || filepath.IsAbs(value) {
			continue
		}
		params[key] = filepath.Join(root, value)
	}
	return params
}

func workspaceKind(name string) string {
	switch name {
	case llm.EditToolName, llm.WriteToolName:
		return acp.ToolKindEdit
	case llm.BashToolName:
		return acp.ToolKindExecute
	case llm.GrepToolName:
		return acp.ToolKindSearch
	}
	return acp.ToolKindRead
}

func workspaceCanonical(name string) string {
	switch name {
	case llm.ListToolName, llm.GrepToolName, llm.FindToolName:
		return llm.ReadToolName
	}
	return name
}

func (b *bridgeHandler) callWorkspace(ctx context.Context, name string, args json.RawMessage) (endmin.MCPResult, error) {
	host := b.host
	if !host.toolActive(workspaceCanonical(name)) {
		return endmin.MCPResult{IsError: true, Text: fmt.Sprintf("%s: %s", ErrInactiveTool.Error(), name)}, nil
	}
	kind := workspaceKind(name)
	if host.stageForbids(kind) {
		return endmin.MCPResult{IsError: true, Text: fmt.Sprintf("%s: %s", ErrPolicyReject.Error(), kind)}, nil
	}
	input, err := decodeInput(args)
	if err != nil {
		return endmin.MCPResult{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
	}
	block, rewritten := host.engine.OnToolCall(ctx, endmin.ToolCallEvent{ToolName: workspaceCanonical(name), Input: input})
	if block != nil && block.Block {
		return endmin.MCPResult{IsError: true, Text: block.Reason}, nil
	}
	if rewritten != nil {
		input = rewritten
	}
	base, ok := host.cwdWorkspace()
	if !ok {
		return endmin.MCPResult{IsError: true, Text: llm.ErrNoWorkspace.Error()}, nil
	}
	set, err := host.workspaceFor(input)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return endmin.MCPResult{}, ctxErr
		}
		return endmin.MCPResult{IsError: true, Text: err.Error()}, nil
	}
	tool, ok := set.index[name]
	if !ok {
		return endmin.MCPResult{IsError: true, Text: fmt.Sprintf("%s: %s", ErrUnknownTool.Error(), name)}, nil
	}
	params, err := json.Marshal(workspaceParams(input, base.root))
	if err != nil {
		return endmin.MCPResult{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
	}
	text, err := tool.Run(ctx, params)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return endmin.MCPResult{}, ctxErr
		}
		return endmin.MCPResult{IsError: true, Text: err.Error()}, nil
	}
	return endmin.MCPResult{Text: text}, nil
}

func (h *Host) checkToolCollision() error {
	for _, spec := range h.describe().Tools {
		if slices.Contains(WorkspaceToolNames, spec.Name) {
			return fmt.Errorf("workflow: engine tool %q collides with a workspace tool", spec.Name)
		}
		if slices.Contains(PassthroughToolNames, spec.Name) {
			return fmt.Errorf("workflow: engine tool %q collides with a passthrough tool", spec.Name)
		}
	}
	for _, name := range WorkspaceToolNames {
		if slices.Contains(PassthroughToolNames, name) {
			return fmt.Errorf("workflow: workspace tool %q collides with a passthrough tool", name)
		}
	}
	return nil
}
