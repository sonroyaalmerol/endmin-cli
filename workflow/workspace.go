package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/internal/agyagent"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/llm"
	"github.com/sonroyaalmerol/snry-agy/internal/pathguard"
)

const (
	agentDescription = "MWP harness agent restricted to the mwp bridge tools."
	agentBody        = "The MWP harness drives this session. Only the `mcp_mwp_*` tools exist: read, ls, grep, find, edit, write and bash operate inside the workspace, and the remaining tools drive the workflow. Native tools are unavailable."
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
	names := append(mwp.ExposedToolNames(), WorkspaceToolNames...)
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

func newWorkspaceSets(log *slog.Logger, cwd, agentDir string, addDirs []string) []workspaceSet {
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
		tools, err := llm.WorkspaceTools(resolved)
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
	if len(h.workspaces) == 0 {
		return workspaceSet{}, false
	}
	return h.workspaces[0], true
}

func (h *Host) workspaceFor(input map[string]any) (workspaceSet, error) {
	if len(h.workspaces) == 0 {
		return workspaceSet{}, llm.ErrNoWorkspace
	}
	set := h.workspaces[0]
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
		return workspaceSet{}, fmt.Errorf("%w: %s; use mwp_read", ErrAgentDirPath, path)
	}
	for _, candidate := range h.workspaces {
		if pathguard.Within(candidate.root, resolved) {
			return candidate, nil
		}
	}
	return workspaceSet{}, fmt.Errorf("%w: %s", llm.ErrPathEscape, path)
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

func (b *bridgeHandler) callWorkspace(ctx context.Context, name string, args json.RawMessage) (mwp.MCPResult, error) {
	host := b.host
	if !host.toolActive(workspaceCanonical(name)) {
		return mwp.MCPResult{IsError: true, Text: fmt.Sprintf("%s: %s", ErrInactiveTool.Error(), name)}, nil
	}
	kind := workspaceKind(name)
	if host.stageForbids(kind) {
		return mwp.MCPResult{IsError: true, Text: fmt.Sprintf("%s: %s", ErrPolicyReject.Error(), kind)}, nil
	}
	input, err := decodeInput(args)
	if err != nil {
		return mwp.MCPResult{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
	}
	set, err := host.workspaceFor(input)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return mwp.MCPResult{}, ctxErr
		}
		return mwp.MCPResult{IsError: true, Text: err.Error()}, nil
	}
	tool, ok := set.index[name]
	if !ok {
		return mwp.MCPResult{IsError: true, Text: fmt.Sprintf("%s: %s", ErrUnknownTool.Error(), name)}, nil
	}
	block, rewritten := host.engine.OnToolCall(ctx, mwp.ToolCallEvent{ToolName: workspaceCanonical(name), Input: input})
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
	text, err := tool.Run(ctx, params)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return mwp.MCPResult{}, ctxErr
		}
		return mwp.MCPResult{IsError: true, Text: err.Error()}, nil
	}
	return mwp.MCPResult{Text: text}, nil
}

func (h *Host) checkToolCollision() error {
	for _, spec := range h.describe().Tools {
		if slices.Contains(WorkspaceToolNames, spec.Name) {
			return fmt.Errorf("workflow: engine tool %q collides with a workspace tool", spec.Name)
		}
	}
	return nil
}
