package workflow

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/pathguard"
)

type StagePolicy struct {
	host    *Host
	profile *agyagent.Profile
}

type PolicyViolation struct {
	ToolCall acp.ToolCallUpdate `json:"toolCall"`
	Reason   string             `json:"reason"`
}

func (p *StagePolicy) Decide(ctx context.Context, req agent.PermissionRequest) (agent.Decision, error) {
	p.host.markPermission(req.Request.ToolCall.ToolCallID)
	return p.check(ctx, req.Request.ToolCall, req.Paths, req.Denied), nil
}

func (p *StagePolicy) check(ctx context.Context, call acp.ToolCallUpdate, resolved, denied []string) agent.Decision {
	if call.Kind == acp.ToolKindThink {
		return agent.Decision{Verdict: agent.VerdictAllow}
	}
	name, input := canonicalCall(call)
	match, bridge := matchBridgeCall(call)
	if bridge {
		if !match.bare {
			return agent.Decision{Verdict: agent.VerdictAllow, Reason: name}
		}
		if decision, ok := p.bareBridgeCheck(ctx, match.tool, input, call, resolved, denied); !ok {
			return decision
		}
		return agent.Decision{Verdict: agent.VerdictAllow, Reason: name}
	}
	if p.profile != nil {
		if residual := residualAgyTool(call); residual != "" {
			if residual == "manage_task" {
				return rejectDecision(fmt.Sprintf("%s: %s", ErrPolicyReject.Error(), residual))
			}
			return agent.Decision{Verdict: agent.VerdictAllow}
		}
		if tool, native := nativeAgyTool(call); native {
			p.host.failFallback(p.host.SessionID(), p.profile, tool)
			return rejectDecision(fmt.Sprintf("%s: native tool %s", agyagent.ErrAgentFallback.Error(), tool))
		}
	}
	if p.host.toolKnown(name) {
		if !p.host.toolActive(name) {
			return rejectDecision(p.host.inactiveTool(name))
		}
	} else if p.host.strictStage() {
		return rejectDecision(p.host.inactiveTool(name))
	}
	if p.host.stageForbids(call.Kind) {
		return rejectDecision(fmt.Sprintf("%s: %s", ErrPolicyReject.Error(), call.Kind))
	}
	if len(denied) > 0 {
		return rejectDecision(fmt.Sprintf("%s: %s", agent.ErrPathDenied.Error(), denied[0]))
	}
	for _, path := range requestPaths(call, resolved) {
		if !p.host.pathAllowed(name, path) {
			return rejectDecision(fmt.Sprintf("%s: %s", agent.ErrPathDenied.Error(), path))
		}
	}
	if p.host.engine != nil {
		block, _ := p.host.engine.OnToolCall(ctx, endmin.ToolCallEvent{ID: call.ToolCallID, ToolName: name, Input: input})
		if block != nil && block.Block {
			return rejectDecision(block.Reason)
		}
	}
	if readOnlyKind(call.Kind) {
		return agent.Decision{Verdict: agent.VerdictAllow}
	}
	return agent.Decision{Verdict: agent.VerdictDefer}
}

func (p *StagePolicy) bareBridgeCheck(ctx context.Context, tool string, input map[string]any, call acp.ToolCallUpdate, resolved, denied []string) (agent.Decision, bool) {
	host := p.host
	canonical := workspaceCanonical(tool)
	if !host.toolActive(canonical) {
		return rejectDecision(host.inactiveTool(tool)), false
	}
	kind := workspaceKind(tool)
	if host.stageForbids(kind) {
		return rejectDecision(fmt.Sprintf("%s: %s", ErrPolicyReject.Error(), kind)), false
	}
	if len(denied) > 0 {
		return rejectDecision(fmt.Sprintf("%s: %s", agent.ErrPathDenied.Error(), denied[0])), false
	}
	for _, path := range requestPaths(call, resolved) {
		if !host.pathAllowed(tool, path) {
			return rejectDecision(fmt.Sprintf("%s: %s", agent.ErrPathDenied.Error(), path)), false
		}
	}
	if host.engine != nil {
		block, _ := host.engine.OnToolCall(ctx, endmin.ToolCallEvent{ID: call.ToolCallID, ToolName: canonical, Input: input})
		if block != nil && block.Block {
			return rejectDecision(block.Reason), false
		}
	}
	return agent.Decision{}, true
}

func rejectDecision(reason string) agent.Decision {
	return agent.Decision{Verdict: agent.VerdictReject, Reason: reason}
}

func requestPaths(call acp.ToolCallUpdate, resolved []string) []string {
	if len(resolved) > 0 {
		return resolved
	}
	input, err := decodeInput(call.RawInput)
	if err != nil {
		input = map[string]any{}
	}
	paths := make([]string, 0, len(call.Locations)+1)
	for _, location := range call.Locations {
		if location.Path != "" {
			paths = append(paths, location.Path)
		}
	}
	if len(paths) == 0 {
		if path := inputPath(input); path != "" {
			paths = append(paths, path)
		}
	}
	return paths
}

var bridgePrefixes = []string{"mcp__workflow__", "mcp_workflow_", "workflow/", "workflow.", "workflow_"}

var bridgeInputKeys = []string{"tool", "name", "toolName", "ToolName", "tool_name"}

var bridgeServerKeys = []string{"server", "ServerName", "serverName"}

type bridgeMatch struct {
	tool string
	bare bool
}

func bridgeCall(call acp.ToolCallUpdate) (string, bool) {
	match, ok := matchBridgeCall(call)
	return match.tool, ok
}

func matchBridgeCall(call acp.ToolCallUpdate) (bridgeMatch, bool) {
	input, err := decodeInput(call.RawInput)
	if err != nil {
		input = map[string]any{}
	}
	for _, serverKey := range bridgeServerKeys {
		server, ok := input[serverKey].(string)
		if !ok || server != BridgeServerURL {
			continue
		}
		for _, key := range bridgeInputKeys {
			if value, ok := input[key].(string); ok {
				if tool, matched := bridgeServerTool(value); matched {
					return bridgeMatch{tool: tool}, true
				}
			}
		}
		return bridgeMatch{}, true
	}
	for _, candidate := range []string{call.Name, call.Title} {
		if tool, ok := bridgeToolName(candidate); ok {
			return bridgeMatch{tool: tool}, true
		}
	}
	if tool, ok := bareWorkspaceCall(call); ok {
		return bridgeMatch{tool: tool, bare: true}, true
	}
	return bridgeMatch{}, false
}

func bareWorkspaceCall(call acp.ToolCallUpdate) (string, bool) {
	input, err := decodeInput(call.RawInput)
	if err != nil {
		return "", false
	}
	for _, candidate := range []string{call.Name, call.Title} {
		name := strings.TrimSpace(candidate)
		if workspaceArgKeys(name) == nil {
			continue
		}
		if workspaceInputMatches(name, input) {
			return name, true
		}
	}
	return "", false
}

func workspaceInputMatches(name string, input map[string]any) bool {
	keys := workspaceArgKeys(name)
	if keys == nil {
		return false
	}
	for _, key := range workspaceRequiredKeys(name) {
		if _, ok := input[key]; !ok {
			return false
		}
	}
	for key := range input {
		if !slices.Contains(keys, key) {
			return false
		}
	}
	return true
}

func workspaceArgKeys(name string) []string {
	switch name {
	case llm.ReadFileToolName:
		return llm.ReadFileArgKeys
	case llm.EditFileToolName:
		return llm.EditFileArgKeys
	case llm.GlobFilesToolName:
		return llm.GlobFilesArgKeys
	case llm.GrepSearchToolName:
		return llm.GrepSearchArgKeys
	}
	return nil
}

func workspaceRequiredKeys(name string) []string {
	switch name {
	case llm.ReadFileToolName:
		return llm.ReadFileRequiredKeys
	case llm.EditFileToolName:
		return llm.EditFileRequiredKeys
	case llm.GlobFilesToolName:
		return llm.GlobFilesRequiredKeys
	case llm.GrepSearchToolName:
		return llm.GrepSearchRequiredKeys
	}
	return nil
}

func bridgeServerTool(value string) (string, bool) {
	if tool, ok := bridgeToolName(value); ok {
		return tool, true
	}
	name := strings.TrimSpace(value)
	if slices.Contains(BridgeToolNames(), name) {
		return name, true
	}
	return "", false
}

func bridgeToolName(value string) (string, bool) {
	name := strings.TrimSpace(value)
	if name == "" {
		return "", false
	}
	if slices.Contains(endmin.ExposedToolNames(), name) {
		return name, true
	}
	lower := strings.ToLower(name)
	bridge := BridgeToolNames()
	for _, prefix := range bridgePrefixes {
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		trimmed := name[len(prefix):]
		if slices.Contains(bridge, trimmed) {
			return trimmed, true
		}
	}
	return "", false
}

var agyNativeTools = []string{
	"read_file",
	"run_command",
	"update_steps",
	"send_message",
	"schedule",
	"invoke_subagent",
	"define_subagent",
	"manage_subagents",
	"write_file",
	"edit_file",
	"search_web",
	"run_workflow",
	"swarm",
	"ask_question",
	"generate_image",
}

var agyResidualTools = []string{"manage_task", "list_resources", "read_resource"}

func nativeAgyTool(call acp.ToolCallUpdate) (string, bool) {
	for _, candidate := range []string{call.Name, call.Title} {
		name := normalizeAgyTool(candidate)
		if name != "" && slices.Contains(agyNativeTools, name) {
			return name, true
		}
	}
	return "", false
}

func residualAgyTool(call acp.ToolCallUpdate) string {
	for _, candidate := range []string{call.Name, call.Title} {
		name := normalizeAgyTool(candidate)
		if name != "" && slices.Contains(agyResidualTools, name) {
			return name
		}
	}
	return ""
}

func normalizeAgyTool(value string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(value)), " ", "_")
}

func canonicalCall(call acp.ToolCallUpdate) (string, map[string]any) {
	input, err := decodeInput(call.RawInput)
	if err != nil {
		input = map[string]any{}
	}
	name := ""
	if call.Name != "" {
		name = endmin.CanonicalToolName(call.Name)
	}
	if name == "" {
		name = kindTool(call.Kind)
	}
	if path := inputPath(input); path != "" {
		input["path"] = path
		return name, input
	}
	for _, location := range call.Locations {
		if location.Path != "" {
			input["path"] = location.Path
			break
		}
	}
	return name, input
}

var inputPathKeys = []string{"path", "file_path", "filePath", "absolutePath", "absolute_path", "TargetFile", "targetFile"}

func inputPath(input map[string]any) string {
	for _, key := range inputPathKeys {
		if value, ok := input[key].(string); ok && value != "" {
			return value
		}
	}
	return ""
}

func kindTool(kind string) string {
	switch kind {
	case acp.ToolKindRead:
		return "read"
	case acp.ToolKindSearch:
		return "grep"
	case acp.ToolKindEdit:
		return "write"
	case acp.ToolKindDelete, acp.ToolKindMove, acp.ToolKindExecute:
		return "bash"
	case acp.ToolKindFetch:
		return "fetch_content"
	case acp.ToolKindThink:
		return "think"
	}
	return "other"
}

func readOnlyKind(kind string) bool {
	switch kind {
	case acp.ToolKindRead, acp.ToolKindSearch, acp.ToolKindFetch, acp.ToolKindThink:
		return true
	}
	return false
}

func writeKind(kind string) bool {
	switch kind {
	case acp.ToolKindEdit, acp.ToolKindDelete, acp.ToolKindMove, acp.ToolKindExecute:
		return true
	}
	return false
}

func (h *Host) strictStage() bool {
	return h.sess.strict()
}

func (h *Host) stageForbids(kind string) bool {
	return h.sess.forbids(kind)
}

func rootedLikeUnix(path string) bool {
	return strings.HasPrefix(path, "/") || strings.HasPrefix(path, `\`)
}

func (h *Host) pathAllowed(tool, path string) bool {
	if path == "" {
		return true
	}
	cwd, dirs := h.paths()
	candidate := path
	if !filepath.IsAbs(candidate) {
		if runtime.GOOS == "windows" && rootedLikeUnix(candidate) {
			candidate = filepath.Join(filepath.VolumeName(cwd)+string(filepath.Separator), candidate)
		} else {
			candidate = filepath.Join(cwd, candidate)
		}
	}
	absolute, err := filepath.Abs(candidate)
	if err != nil {
		return false
	}
	resolved := pathguard.ResolveLenient(absolute)
	for i := -1; i < len(dirs); i++ {
		root := cwd
		if i >= 0 {
			root = dirs[i]
		}
		rootResolved := pathguard.ResolveLenient(root)
		if pathguard.Within(rootResolved, resolved) {
			return true
		}
	}
	return h.outsideAllowed(tool, resolved)
}
