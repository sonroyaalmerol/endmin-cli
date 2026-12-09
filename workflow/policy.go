package workflow

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/agent"
	"github.com/sonroyaalmerol/snry-ai-logic/mwp"
)

type StagePolicy struct {
	host *Host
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
	if _, bridge := bridgeCall(call); bridge {
		return agent.Decision{Verdict: agent.VerdictAllow, Reason: name}
	}
	if p.host.toolKnown(name) {
		if !p.host.toolActive(name) {
			return rejectDecision(fmt.Sprintf("%s: %s", ErrInactiveTool.Error(), name))
		}
	} else if p.host.strictStage() {
		return rejectDecision(fmt.Sprintf("%s: %s", ErrInactiveTool.Error(), name))
	}
	if p.host.stageForbids(call.Kind) {
		return rejectDecision(fmt.Sprintf("%s: %s", ErrPolicyReject.Error(), call.Kind))
	}
	if len(denied) > 0 {
		return rejectDecision(fmt.Sprintf("%s: %s", agent.ErrPathDenied.Error(), denied[0]))
	}
	for _, path := range requestPaths(call, resolved) {
		if !p.host.pathAllowed(path) {
			return rejectDecision(fmt.Sprintf("%s: %s", agent.ErrPathDenied.Error(), path))
		}
	}
	if p.host.engine != nil {
		block, _ := p.host.engine.OnToolCall(ctx, mwp.ToolCallEvent{ToolName: name, Input: input})
		if block != nil && block.Block {
			return rejectDecision(block.Reason)
		}
	}
	if readOnlyKind(call.Kind) {
		return agent.Decision{Verdict: agent.VerdictAllow}
	}
	return agent.Decision{Verdict: agent.VerdictDefer}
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

var bridgePrefixes = []string{"mcp__mwp__", "mcp_mwp_", "mwp/", "mwp.", "mwp_"}

var bridgeInputKeys = []string{"tool", "name", "toolName", "tool_name"}

func bridgeCall(call acp.ToolCallUpdate) (string, bool) {
	input, _ := decodeInput(call.RawInput)
	if server, ok := input["server"].(string); ok && server == BridgeServerURL {
		for _, key := range bridgeInputKeys {
			if value, ok := input[key].(string); ok {
				if tool, matched := bridgeToolName(value); matched {
					return tool, true
				}
			}
		}
		return "", true
	}
	for _, candidate := range []string{call.Name, call.Title} {
		if tool, ok := bridgeToolName(candidate); ok {
			return tool, true
		}
	}
	return "", false
}

func bridgeToolName(value string) (string, bool) {
	name := strings.TrimSpace(value)
	if name == "" {
		return "", false
	}
	exposed := mwp.ExposedToolNames()
	if slices.Contains(exposed, name) {
		return name, true
	}
	lower := strings.ToLower(name)
	for _, prefix := range bridgePrefixes {
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		trimmed := name[len(prefix):]
		if slices.Contains(exposed, trimmed) {
			return trimmed, true
		}
	}
	return "", false
}

func canonicalCall(call acp.ToolCallUpdate) (string, map[string]any) {
	input, err := decodeInput(call.RawInput)
	if err != nil {
		input = map[string]any{}
	}
	name := ""
	if call.Name != "" {
		name = mwp.CanonicalToolName(call.Name)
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
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	return h.live && h.stage < mwp.StageExecute
}

func (h *Host) stageForbids(kind string) bool {
	h.sessMu.Lock()
	live := h.live
	stage := h.stage
	h.sessMu.Unlock()
	if !live || stage >= mwp.StageExecute {
		return false
	}
	return writeKind(kind)
}

func (h *Host) pathAllowed(path string) bool {
	if path == "" {
		return true
	}
	cwd, dirs := h.paths()
	candidate := path
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(cwd, candidate)
	}
	absolute, err := filepath.Abs(candidate)
	if err != nil {
		return false
	}
	resolved := resolveExisting(absolute)
	for _, root := range append([]string{cwd}, dirs...) {
		rootResolved := resolveExisting(root)
		relative, err := filepath.Rel(rootResolved, resolved)
		if err != nil {
			continue
		}
		if relative == ".." {
			continue
		}
		if len(relative) >= 3 && relative[:3] == ".."+string(filepath.Separator) {
			continue
		}
		return true
	}
	return false
}

func resolveExisting(path string) string {
	current := path
	suffix := ""
	for {
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			if suffix == "" {
				return resolved
			}
			return filepath.Join(resolved, suffix)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return path
		}
		suffix = filepath.Join(filepath.Base(current), suffix)
		current = parent
	}
}

func (h *Host) policy() agent.PermissionPolicy {
	return &StagePolicy{host: h}
}
