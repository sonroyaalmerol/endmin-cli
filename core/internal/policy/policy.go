package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/program"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/manifest"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

const BridgeServerURL = "workflow"

var ErrPolicyReject = errors.New("workflow: the stage policy rejected the call")

type PolicyViolation struct {
	ToolCall acp.ToolCallUpdate `json:"toolCall"`
	Reason   string             `json:"reason"`
}

type Tools struct {
	Bridge []string
	Types  []string
}

type Host interface {
	MarkPermission(callID string)
	RecordPolicyBlock(name, reason string)
	Away() bool
	DecidePermission(ctx context.Context, req agent.PermissionRequest) agent.Decision
	PastEnd() (string, bool)
	FailFallback(profile *agent.AgyProfile, tool string)
	ToolKnown(name string) bool
	ToolActive(name string) bool
	InactiveTool(name string) string
	PathAllowed(ctx context.Context, path string, mode guard.Access) error
	OnToolCall(ctx context.Context, event adapter.ToolCallEvent) *adapter.Block
	Cwd() string
	Tools() Tools
}

type StagePolicy struct {
	host    Host
	profile *agent.AgyProfile
}

func New(host Host, profile *agent.AgyProfile) *StagePolicy {
	return &StagePolicy{host: host, profile: profile}
}

func (p *StagePolicy) Decide(ctx context.Context, req agent.PermissionRequest) (agent.Decision, error) {
	p.host.MarkPermission(req.Request.ToolCall.ToolCallID)
	req.Request.ToolCall = unwrapRunTool(req.Request.ToolCall)
	decision := p.check(ctx, req.Request.ToolCall, req.Paths, req.Denied)
	if decision.Verdict == agent.VerdictReject {
		name, _ := CanonicalCall(req.Request.ToolCall)
		p.host.RecordPolicyBlock(name, decision.Reason)
	}
	if decision.Verdict == agent.VerdictDefer && p.host.Away() {
		return p.host.DecidePermission(ctx, req), nil
	}
	return decision, nil
}

func (p *StagePolicy) Check(ctx context.Context, call acp.ToolCallUpdate, resolved, denied []string) agent.Decision {
	return p.check(ctx, call, resolved, denied)
}

func unwrapRunTool(call acp.ToolCallUpdate) acp.ToolCallUpdate {
	reported := call.Name
	if reported == "" {
		reported = call.Title
	}
	name, args := mcp.Unwrapped(reported, call.RawInput)
	if name == reported {
		return call
	}
	call.Name, call.Title, call.RawInput = name, name, args
	call.Kind = unwrappedKind(name)
	return call
}

func unwrappedKind(name string) string {
	switch name {
	case toolloop.RunProgramToolName, toolloop.BackgroundToolName:
		return acp.ToolKindExecute
	case toolloop.ReadToolName, toolloop.ReadFileToolName:
		return acp.ToolKindRead
	case toolloop.ListToolName, toolloop.GlobFilesToolName, toolloop.GrepSearchToolName, toolloop.WebSearchToolName:
		return acp.ToolKindSearch
	case toolloop.WebFetchToolName:
		return acp.ToolKindFetch
	}
	return acp.ToolKindOther
}

func (p *StagePolicy) check(ctx context.Context, call acp.ToolCallUpdate, resolved, denied []string) agent.Decision {
	call = unwrapRunTool(call)
	if call.Kind == acp.ToolKindThink {
		return agent.Decision{Verdict: agent.VerdictAllow}
	}
	name, input := CanonicalCall(call)
	match, bridge := matchBridgeCall(call, p.host.Tools())
	if !bridge {
		if text, ended := p.host.PastEnd(); ended {
			return RejectDecision(text)
		}
	}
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
		if residual := ResidualAgyTool(call); residual != "" {
			if residual == "manage_task" {
				return RejectDecision(fmt.Sprintf("%s: %s", ErrPolicyReject.Error(), residual))
			}
			return agent.Decision{Verdict: agent.VerdictAllow}
		}
		if tool, native := NativeAgyTool(call); native {
			p.host.FailFallback(p.profile, tool)
			return RejectDecision(fmt.Sprintf("%s: native tool %s", agent.ErrAgyAgentFallback.Error(), tool))
		}
	}
	if p.host.ToolKnown(name) && !p.host.ToolActive(name) {
		return RejectDecision(p.host.InactiveTool(name))
	}
	if len(denied) > 0 {
		return RejectDecision(fmt.Sprintf("%s: %s", agent.ErrPathDenied.Error(), denied[0]))
	}
	for _, path := range requestPaths(call, resolved) {
		if err := p.host.PathAllowed(ctx, path, accessOf(name, call)); err != nil {
			return RejectDecision(fmt.Sprintf("%s: %s. %s", agent.ErrPathDenied.Error(), path, err))
		}
	}
	block := p.host.OnToolCall(ctx, adapter.ToolCallEvent{ID: call.ToolCallID, ToolName: name, Input: input})
	if block != nil && block.Block {
		return RejectDecision(block.Reason)
	}
	if readOnlyKind(call.Kind) {
		return agent.Decision{Verdict: agent.VerdictAllow}
	}
	if command := ShellCommandOf(call); command != "" {
		if discards := shell.Assess(shell.Sh, command, shell.Where{Root: p.host.Cwd()}).Discards; discards != "" {
			return RejectDecision("`" + discards + "` discards uncommitted changes, which may be the user's own work: refused. Undo your own edits, and leave changes you did not make alone.")
		}
	}
	return agent.Decision{Verdict: agent.VerdictDefer}
}

func (p *StagePolicy) bareBridgeCheck(ctx context.Context, tool string, input map[string]any, call acp.ToolCallUpdate, resolved, denied []string) (agent.Decision, bool) {
	host := p.host
	canonical := WorkspaceCanonical(tool)
	if !host.ToolActive(canonical) {
		return RejectDecision(host.InactiveTool(tool)), false
	}
	if len(denied) > 0 {
		return RejectDecision(fmt.Sprintf("%s: %s", agent.ErrPathDenied.Error(), denied[0])), false
	}
	for _, path := range requestPaths(call, resolved) {
		if err := host.PathAllowed(ctx, path, accessOf(canonical, call)); err != nil {
			return RejectDecision(fmt.Sprintf("%s: %s. %s", agent.ErrPathDenied.Error(), path, err)), false
		}
	}
	block := host.OnToolCall(ctx, adapter.ToolCallEvent{ID: call.ToolCallID, ToolName: canonical, Input: input})
	if block != nil && block.Block {
		return RejectDecision(block.Reason), false
	}
	return agent.Decision{}, true
}

func RejectDecision(reason string) agent.Decision {
	return agent.Decision{Verdict: agent.VerdictReject, Reason: reason}
}

func requestPaths(call acp.ToolCallUpdate, resolved []string) []string {
	input, err := DecodeInput(call.RawInput)
	if err != nil {
		input = map[string]any{}
	}
	edited := toolloop.InputEditPaths(input)
	if len(resolved) > 0 {
		return append(slices.Clip(resolved), edited...)
	}
	paths := make([]string, 0, len(call.Locations)+1)
	for _, location := range call.Locations {
		if location.Path != "" {
			paths = append(paths, location.Path)
		}
	}
	if len(paths) == 0 {
		if path := InputPath(input); path != "" {
			paths = append(paths, path)
		}
	}
	return append(paths, edited...)
}

// AgyServerName is the name agy knows the bridge of a stage by.
func AgyServerName(stages *adapter.Stages, stage int) string {
	switch {
	case !stages.Valid(stage):
		return BridgeServerURL
	case stages.Flow == workflow.Coding:
		return BridgeServerURL + "_" + stages.Name(stage)
	}
	// The policy has to know a server by its name alone, so the stages of the
	// user's workflows are numbered.
	return numberedServer(stage)
}

func numberedServer(stage int) string { return fmt.Sprintf("%s_s%d", BridgeServerURL, stage+1) }

// bridgeServers are the names a bridge can have.
var bridgeServers = func() []string {
	names := []string{BridgeServerURL}
	for _, stage := range workflow.Coding.Names() {
		names = append(names, BridgeServerURL+"_"+stage)
	}
	for stage := range manifest.MaxStages {
		names = append(names, numberedServer(stage))
	}
	return names
}()

func isBridgeServer(name string) bool { return slices.Contains(bridgeServers, name) }

var bridgePrefixes = func() []string {
	var prefixes []string
	for _, server := range bridgeServers {
		prefixes = append(prefixes, "mcp__"+server+"__", "mcp_"+server+"_", server+"/", server+".", server+"_")
	}
	return prefixes
}()

var bridgeInputKeys = []string{"tool", "name", "toolName", "ToolName", "tool_name"}

var BridgeServerKeys = []string{"server", "ServerName", "serverName"}

type bridgeMatch struct {
	tool string
	bare bool
}

func BridgeCall(call acp.ToolCallUpdate, tools Tools) (string, bool) {
	match, ok := matchBridgeCall(call, tools)
	return match.tool, ok
}

func matchBridgeCall(call acp.ToolCallUpdate, tools Tools) (bridgeMatch, bool) {
	input, err := DecodeInput(call.RawInput)
	if err != nil {
		input = map[string]any{}
	}
	for _, serverKey := range BridgeServerKeys {
		server, ok := input[serverKey].(string)
		if !ok || !isBridgeServer(server) {
			continue
		}
		for _, key := range bridgeInputKeys {
			if value, ok := input[key].(string); ok {
				if tool, matched := bridgeServerTool(value, tools); matched {
					return bridgeMatch{tool: tool}, true
				}
			}
		}
		return bridgeMatch{}, true
	}
	for _, candidate := range []string{call.Name, call.Title} {
		if tool, ok := bridgeToolName(candidate, tools); ok {
			return bridgeMatch{tool: tool}, true
		}
	}
	if tool, ok := bareWorkspaceCall(call); ok {
		return bridgeMatch{tool: tool, bare: true}, true
	}
	return bridgeMatch{}, false
}

func bareWorkspaceCall(call acp.ToolCallUpdate) (string, bool) {
	input, err := DecodeInput(call.RawInput)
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
	for _, key := range workspaceRequiredKeys(name, input) {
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
	case toolloop.ReadFileToolName:
		return toolloop.ReadFileArgKeys
	case toolloop.EditFileToolName:
		return toolloop.EditFileArgKeys
	case toolloop.GlobFilesToolName:
		return toolloop.GlobFilesArgKeys
	case toolloop.GrepSearchToolName:
		return toolloop.GrepSearchArgKeys
	}
	return nil
}

func workspaceRequiredKeys(name string, input map[string]any) []string {
	switch name {
	case toolloop.ReadFileToolName:
		return toolloop.ReadFileRequiredKeys
	case toolloop.EditFileToolName:
		return toolloop.EditFileRequiredKeys(input)
	case toolloop.GlobFilesToolName:
		return toolloop.GlobFilesRequiredKeys
	case toolloop.GrepSearchToolName:
		return toolloop.GrepSearchRequiredKeys
	}
	return nil
}

func bridgeServerTool(value string, tools Tools) (string, bool) {
	if tool, ok := bridgeToolName(value, tools); ok {
		return tool, true
	}
	name := strings.TrimSpace(value)
	if slices.Contains(tools.Bridge, name) {
		return name, true
	}
	return "", false
}

func bridgeToolName(value string, tools Tools) (string, bool) {
	name := strings.TrimSpace(value)
	if name == "" {
		return "", false
	}
	if slices.Contains(tools.Types, name) {
		return name, true
	}
	lower := strings.ToLower(name)
	for _, prefix := range bridgePrefixes {
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		trimmed := name[len(prefix):]
		if slices.Contains(tools.Bridge, trimmed) {
			return trimmed, true
		}
	}
	return "", false
}

func NativeAgyTool(call acp.ToolCallUpdate) (string, bool) {
	for _, candidate := range []string{call.Name, call.Title} {
		name := normalizeAgyTool(candidate)
		if name != "" && slices.Contains(agent.AgyNativeTools, name) {
			return name, true
		}
	}
	return "", false
}

func ResidualAgyTool(call acp.ToolCallUpdate) string {
	for _, candidate := range []string{call.Name, call.Title} {
		name := normalizeAgyTool(candidate)
		if name != "" && slices.Contains(agent.AgyResidualTools, name) {
			return name
		}
	}
	return ""
}

func normalizeAgyTool(value string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(value)), " ", "_")
}

func CanonicalCall(call acp.ToolCallUpdate) (string, map[string]any) {
	input, err := DecodeInput(call.RawInput)
	if err != nil {
		input = map[string]any{}
	}
	name := ""
	if call.Name != "" {
		name = coding.CanonicalToolName(call.Name)
	}
	if name == "" {
		name = kindTool(call.Kind)
	}
	if path := InputPath(input); path != "" {
		input[pathKey] = path
		return name, input
	}
	for _, location := range call.Locations {
		if location.Path != "" {
			input[pathKey] = location.Path
			break
		}
	}
	return name, input
}

func ShellCommandOf(call acp.ToolCallUpdate) string {
	if call.Kind != acp.ToolKindExecute {
		return ""
	}
	input, err := DecodeInput(call.RawInput)
	if err != nil {
		return ""
	}
	for _, key := range []string{"command", "cmd", "CommandLine", "commandLine", "script"} {
		if command, ok := input[key].(string); ok && strings.TrimSpace(command) != "" {
			return command
		}
	}
	return program.Line(call.RawInput)
}

const pathKey = "path"

var InputPathKeys = []string{pathKey, "file_path", "filePath", "absolutePath", "absolute_path", "TargetFile", "targetFile"}

func InputPath(input map[string]any) string {
	for _, key := range InputPathKeys {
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
		return toolloop.RunProgramToolName
	case acp.ToolKindFetch:
		return "fetch_content"
	case acp.ToolKindThink:
		return "think"
	}
	return "other"
}

func accessOf(name string, call acp.ToolCallUpdate) guard.Access {
	if readOnlyKind(call.Kind) || readOnlyTool(name) {
		return guard.ReadAccess
	}
	return guard.WriteAccess
}

func readOnlyTool(name string) bool {
	switch name {
	case toolloop.ReadToolName, toolloop.ReadFileToolName, toolloop.ListToolName, toolloop.GlobFilesToolName, toolloop.GrepSearchToolName:
		return true
	}
	return false
}

func readOnlyKind(kind string) bool {
	switch kind {
	case acp.ToolKindRead, acp.ToolKindSearch, acp.ToolKindFetch, acp.ToolKindThink:
		return true
	}
	return false
}

func RootedLikeUnix(path string) bool {
	return strings.HasPrefix(path, "/") || strings.HasPrefix(path, `\`)
}

func WorkspaceCanonical(name string) string {
	switch name {
	case toolloop.ListToolName, toolloop.ReadFileToolName, toolloop.GlobFilesToolName, toolloop.GrepSearchToolName:
		return toolloop.ReadToolName
	case toolloop.EditFileToolName:
		return toolloop.EditToolName
	}
	return name
}

func DecodeInput(raw json.RawMessage) (map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return map[string]any{}, nil
	}
	var input map[string]any
	if err := base.Unmarshal(trimmed, &input); err != nil {
		return nil, err
	}
	if input == nil {
		return map[string]any{}, nil
	}
	return input, nil
}
