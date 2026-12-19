package core

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

type StagePolicy struct {
	host    *Host
	profile *agent.AgyProfile
}

type PolicyViolation struct {
	ToolCall acp.ToolCallUpdate `json:"toolCall"`
	Reason   string             `json:"reason"`
}

func (p *StagePolicy) Decide(ctx context.Context, req agent.PermissionRequest) (agent.Decision, error) {
	p.host.markPermission(req.Request.ToolCall.ToolCallID)
	decision := p.check(ctx, req.Request.ToolCall, req.Paths, req.Denied)
	if decision.Verdict == agent.VerdictReject {
		name, _ := canonicalCall(req.Request.ToolCall)
		p.host.recordEvent(metrics.EventPolicyBlock, name, decision.Reason)
	}
	if decision.Verdict == agent.VerdictDefer && p.host.Away() {
		return p.host.decidePermission(ctx, req), nil
	}
	return decision, nil
}

func (p *StagePolicy) check(ctx context.Context, call acp.ToolCallUpdate, resolved, denied []string) agent.Decision {
	if call.Kind == acp.ToolKindThink {
		return agent.Decision{Verdict: agent.VerdictAllow}
	}
	name, input := canonicalCall(call)
	match, bridge := matchBridgeCall(call)
	if !bridge {
		if text, ended := p.host.pastEnd(); ended {
			return rejectDecision(text)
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
		if residual := residualAgyTool(call); residual != "" {
			if residual == "manage_task" {
				return rejectDecision(fmt.Sprintf("%s: %s", ErrPolicyReject.Error(), residual))
			}
			return agent.Decision{Verdict: agent.VerdictAllow}
		}
		if tool, native := nativeAgyTool(call); native {
			p.host.failFallback(p.host.SessionID(), p.profile, tool)
			return rejectDecision(fmt.Sprintf("%s: native tool %s", agent.ErrAgyAgentFallback.Error(), tool))
		}
	}
	if p.host.toolKnown(name) && !p.host.toolActive(name) {
		return rejectDecision(p.host.inactiveTool(name))
	}
	if len(denied) > 0 {
		return rejectDecision(fmt.Sprintf("%s: %s", agent.ErrPathDenied.Error(), denied[0]))
	}
	for _, path := range requestPaths(call, resolved) {
		if !p.host.pathAllowed(name, path) {
			return rejectDecision(fmt.Sprintf("%s: %s", agent.ErrPathDenied.Error(), path))
		}
	}
	if p.host.driver != nil {
		block, _ := p.host.driver.OnToolCall(ctx, adapter.ToolCallEvent{ID: call.ToolCallID, ToolName: name, Input: input})
		if block != nil && block.Block {
			return rejectDecision(block.Reason)
		}
	}
	if readOnlyKind(call.Kind) {
		return agent.Decision{Verdict: agent.VerdictAllow}
	}
	if command := shellCommandOf(call); command != "" {
		if discards := shell.Assess(shell.Sh, command, shell.Where{Root: p.host.Cwd()}).Discards; discards != "" {
			return rejectDecision("`" + discards + "` discards uncommitted changes, which may be the user's own work: refused. Undo your own edits, and leave changes you did not make alone.")
		}
	}
	return agent.Decision{Verdict: agent.VerdictDefer}
}

func (p *StagePolicy) bareBridgeCheck(ctx context.Context, tool string, input map[string]any, call acp.ToolCallUpdate, resolved, denied []string) (agent.Decision, bool) {
	host := p.host
	canonical := workspaceCanonical(tool)
	if !host.toolActive(canonical) {
		return rejectDecision(host.inactiveTool(tool)), false
	}
	if len(denied) > 0 {
		return rejectDecision(fmt.Sprintf("%s: %s", agent.ErrPathDenied.Error(), denied[0])), false
	}
	for _, path := range requestPaths(call, resolved) {
		if !host.pathAllowed(tool, path) {
			return rejectDecision(fmt.Sprintf("%s: %s", agent.ErrPathDenied.Error(), path)), false
		}
	}
	if host.driver != nil {
		block, _ := host.driver.OnToolCall(ctx, adapter.ToolCallEvent{ID: call.ToolCallID, ToolName: canonical, Input: input})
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

func agyServerName(stage int) string {
	if workflow.ValidStage(stage) {
		return BridgeServerURL + "_" + workflow.Stages[stage].Name
	}
	return BridgeServerURL
}

func isBridgeServer(name string) bool {
	if name == BridgeServerURL {
		return true
	}
	for i := range workflow.Stages {
		if name == agyServerName(i) {
			return true
		}
	}
	return false
}

var bridgePrefixes = func() []string {
	var prefixes []string
	for stage := -1; stage < len(workflow.Stages); stage++ {
		server := agyServerName(stage)
		prefixes = append(prefixes, "mcp__"+server+"__", "mcp_"+server+"_", server+"/", server+".", server+"_")
	}
	return prefixes
}()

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
		if !ok || !isBridgeServer(server) {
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

func workspaceRequiredKeys(name string) []string {
	switch name {
	case toolloop.ReadFileToolName:
		return toolloop.ReadFileRequiredKeys
	case toolloop.EditFileToolName:
		return toolloop.EditFileRequiredKeys
	case toolloop.GlobFilesToolName:
		return toolloop.GlobFilesRequiredKeys
	case toolloop.GrepSearchToolName:
		return toolloop.GrepSearchRequiredKeys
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
	if slices.Contains(typeToolNames(), name) {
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

func nativeAgyTool(call acp.ToolCallUpdate) (string, bool) {
	for _, candidate := range []string{call.Name, call.Title} {
		name := normalizeAgyTool(candidate)
		if name != "" && slices.Contains(agent.AgyNativeTools, name) {
			return name, true
		}
	}
	return "", false
}

func residualAgyTool(call acp.ToolCallUpdate) string {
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

func canonicalCall(call acp.ToolCallUpdate) (string, map[string]any) {
	input, err := decodeInput(call.RawInput)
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

// shellCommandOf is the command line of an agent's own shell tool.
func shellCommandOf(call acp.ToolCallUpdate) string {
	if call.Kind != acp.ToolKindExecute {
		return ""
	}
	input, err := decodeInput(call.RawInput)
	if err != nil {
		return ""
	}
	for _, key := range []string{"command", "cmd", "CommandLine", "commandLine", "script"} {
		if command, ok := input[key].(string); ok && strings.TrimSpace(command) != "" {
			return command
		}
	}
	return ""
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
	resolved := fspath.ResolveLenient(absolute)
	for i := -1; i < len(dirs); i++ {
		root := cwd
		if i >= 0 {
			root = dirs[i]
		}
		rootResolved := fspath.ResolveLenient(root)
		if fspath.Within(rootResolved, resolved) {
			return true
		}
	}
	return h.outsideAllowed(tool, resolved)
}

// governancePrefix tells the model which tool the workflow type blocked and why.
const governancePrefix = "The %s call was blocked by the %s workflow: %s. Continue the current stage within its rules."

func (h *Host) watch(sub *agent.Subscription) {
	for {
		select {
		case event, ok := <-sub.Events():
			if !ok {
				return
			}
			h.observe(event)
		case <-h.driverCtx.Done():
			return
		}
	}
}

func (h *Host) observe(event agent.Event) {
	if event.SessionID != "" && event.SessionID != h.SessionID() {
		return
	}
	if h.meter.Observe(event, h.sess.desiredModel(), time.Now()) {
		h.statusChanged()
	}
	h.notePermission(event)
	h.observeNativeCall(event)
	if h.inTurn.firstOut.IsZero() && !h.inTurn.started.IsZero() && agentOutput(event.Type) {
		h.inTurn.firstOut = time.Now()
	}
	if event.Type == agent.EventMessageChunk {
		if chunk, ok := event.Data.(agent.TextChunk); ok && chunk.Content.Type == "text" {
			h.said.Said(chunk.Content.Text)
		}
		return
	}
	switch event.Type {
	case agent.EventTurnStart:
		h.inTurn = turnUsage{started: time.Now()}
	case agent.EventTurnEnd:
		h.recordTurnEnd(event)
		end, ok := event.Data.(agent.TurnEnd)
		if ok && end.Usage != nil && !h.inTurn.metered && !h.apiSession() {
			h.recordTurnUsage(*end.Usage, h.inTurn)
		}
		h.inTurn = turnUsage{}
	case agent.EventUsage:
		usage, ok := event.Data.(acp.UsageUpdate)
		if !ok || usage.Meta == nil {
			return
		}
		h.driver.OnUsage(h.driverCtx, adapter.UsageEvent{PromptTokens: usage.Meta.PromptTokens, CompletionTokens: usage.Meta.CompletionTokens, ContextWindow: usage.Size})
		// API sessions are metered by llm.Client, which records every call it
		// makes; recording their usage here again would double-count them.
		if usage.Meta.PromptTokens+usage.Meta.CompletionTokens > 0 && !h.apiSession() {
			h.inTurn.metered = true
			h.recordUsage(usage)
		}
		return
	}
	var call acp.ToolCallUpdate
	switch event.Type {
	case agent.EventToolCall, agent.EventToolCallUpdate:
		value, ok := event.Data.(acp.ToolCallUpdate)
		if !ok {
			return
		}
		call = value
		h.queue.CountTool()
	default:
		return
	}
	if call.ToolCallID == "" || h.permissionSeen(call.ToolCallID) {
		return
	}
	if call.Status != acp.ToolStatusInProgress && call.Status != acp.ToolStatusCompleted {
		return
	}
	if call.Kind == acp.ToolKindThink {
		return
	}
	if _, bridge := bridgeCall(call); bridge {
		return
	}
	profile := h.profileFor(event.SessionID)
	if profile != nil {
		if residualAgyTool(call) != "" {
			return
		}
		name, native := nativeAgyTool(call)
		if !native {
			h.log.Debug("workflow: unrecognised tool call", "name", call.Name, "title", call.Title, "kind", call.Kind)
			return
		}
		h.failFallback(event.SessionID, profile, name)
		return
	}
	policy := &StagePolicy{host: h, profile: profile}
	decision := policy.check(h.driverCtx, call, nil, nil)
	if decision.Verdict != agent.VerdictReject {
		return
	}
	name, _ := canonicalCall(call)
	if !h.opts.BypassToolGuard {
		h.queue.SetViolation()
		h.blockNotice(event.SessionID, name, decision.Reason)
		h.spawn(h.cancelTurn)
	}
	h.emit(EventPolicyViolation, event.SessionID, PolicyViolation{ToolCall: call, Reason: decision.Reason})
	h.recordEvent(metrics.EventPolicyBlock, name, decision.Reason)
}

// apiSession says whether the session's active backend speaks the HTTP model
// API directly. The registry answers for a model it knows; a missing registry
// or an unresolved model falls back to the runtime key the pool started.
func (h *Host) apiSession() bool {
	if reg := h.opts.Registry; reg != nil {
		if backend, _, err := reg.Resolve(h.sess.desiredModel()); err == nil {
			return backend.Kind() == agent.KindAPI
		}
	}
	return h.activeRuntime().runtimeKey() == "api"
}

// recordUsage emits the call record of a session that is not metered by
// llm.Client, such as an agy or acp session.
func (h *Host) recordUsage(usage acp.UsageUpdate) {
	ctx := metrics.WithScope(h.metricsCtx(h.driverCtx), metrics.CallScope{Operation: "chat"})
	h.metrics.RecordCall(ctx, h.usageCallRecord(h.sess.desiredModel(), usage))
}

// turnUsage is the agent's turn in hand: when it started, when the agent
// first answered, and whether its usage updates already carried the turn's
// tokens.
type turnUsage struct {
	started  time.Time
	firstOut time.Time
	metered  bool
}

// agentOutput says whether an event is the agent answering, the moment an
// API call would count as its first token.
func (t turnUsage) ttft() time.Duration {
	if t.firstOut.IsZero() {
		return 0
	}
	return t.firstOut.Sub(t.started)
}

func agentOutput(kind agent.EventType) bool {
	switch kind {
	case agent.EventMessageChunk, agent.EventThoughtChunk, agent.EventToolCall:
		return true
	}
	return false
}

// recordTurnUsage records a turn of an agent, such as agy, that reports its
// tokens only once the turn ends.
func (h *Host) recordTurnUsage(usage acp.PromptUsage, turn turnUsage) {
	if usage.InputTokens+usage.OutputTokens+usage.CachedReadTokens == 0 {
		return
	}
	ctx := metrics.WithScope(h.metricsCtx(h.driverCtx), metrics.CallScope{Operation: "chat"})
	provider, id := h.model()
	h.metrics.RecordCall(ctx, metrics.CallRecord{
		Provider:         provider,
		RequestModel:     id,
		PromptTokens:     usage.InputTokens + usage.CachedReadTokens,
		CompletionTokens: usage.OutputTokens,
		ReasoningTokens:  usage.ThoughtTokens,
		CacheReadTokens:  usage.CachedReadTokens,
		CacheWriteTokens: usage.CachedWriteTokens,
		Duration:         time.Since(turn.started),
		TTFT:             turn.ttft(),
	})
}

// usageCallRecord builds the call record of a usage report that never passed
// through llm.Client, whose model key still carries its provider.
func (h *Host) usageCallRecord(model string, usage acp.UsageUpdate) metrics.CallRecord {
	provider, id := h.modelRef(model)
	return metrics.CallRecord{
		Provider:         provider,
		RequestModel:     id,
		PromptTokens:     usage.Meta.PromptTokens,
		CompletionTokens: usage.Meta.CompletionTokens,
		ReasoningTokens:  usage.Meta.ReasoningTokens,
		CacheReadTokens:  usage.Meta.CacheReadTokens,
		CacheWriteTokens: usage.Meta.CacheWriteTokens,
		ContextWindow:    int(usage.Size),
	}
}

func (h *Host) failFallback(sessionID string, profile *agent.AgyProfile, tool string) {
	if profile == nil {
		return
	}
	reason := "native tool " + tool
	h.fallbackOnce.Do(func() {
		h.emit(EventAgentFallback, sessionID, AgentFallback{Agent: profile.Name, LogFile: profile.LogFile, Reason: reason})
		h.emitError(sessionID, fmt.Sprintf("%s: %s", agent.ErrAgyAgentFallback.Error(), reason))
		h.spawn(h.cancelTurn)
		if h.driverCancel != nil {
			h.driverCancel()
		}
	})
}

func (h *Host) blockNotice(sessionID, tool, reason string) {
	notice := fmt.Sprintf(governancePrefix, tool, h.driver.TypeName(), reason)
	if over := h.queue.GuardBlocked(notice); over {
		h.emitError(sessionID, fmt.Sprintf("workflow: tool guard stopped re-prompting after %d blocked calls", conversation.MaxGuardNotices))
	}
}

func (h *Host) reviewGuard(violation bool) {
	h.queue.ReviewGuard(violation)
}

func (h *Host) enqueueNotice(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	notice := h.queue.TakeNotice()
	if notice == "" {
		return
	}
	h.enqueue(conversation.Item{Text: notice, Governance: true})
}

func (h *Host) hasPendingPrompt() bool {
	return h.queue.HasPendingPrompt()
}
