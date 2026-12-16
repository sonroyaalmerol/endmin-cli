package views

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/webui/ui"
)

func permissionOptionKind(p PermissionCard) string {
	if p.OptionKind != "" {
		return p.OptionKind
	}
	id := strings.ToLower(p.OptionID)
	switch {
	case strings.Contains(id, "allow"):
		return "allow"
	case strings.Contains(id, "reject"):
		return "reject"
	default:
		return ""
	}
}

func PermissionOutcomeLabel(p PermissionCard) string {
	if p.Cancelled || p.Expired {
		return "EXPIRED"
	}
	kind := permissionOptionKind(p)
	switch {
	case strings.HasPrefix(kind, "allow"):
		return "APPROVED"
	case strings.HasPrefix(kind, "reject"):
		return "REJECTED"
	default:
		return "RESOLVED"
	}
}

func PermissionOutcomeVariant(p PermissionCard) ui.BadgeVariant {
	if p.Cancelled || p.Expired {
		return ui.BadgeStatus
	}
	kind := permissionOptionKind(p)
	switch {
	case strings.HasPrefix(kind, "allow"):
		return ui.BadgeSuccess
	case strings.HasPrefix(kind, "reject"):
		return ui.BadgeError
	default:
		return ui.BadgeStatus
	}
}

func ToolStatusBadgeVariant(status string) ui.BadgeVariant {
	switch status {
	case "failed":
		return ui.BadgeError
	case "in_progress", "pending":
		return ui.BadgeNumeric
	case "completed":
		return ui.BadgeSuccess
	default:
		return ui.BadgeStatus
	}
}

func DiffLineClass(op string) string {
	switch op {
	case "add":
		return "bg-light-tertiary-container/20 dark:bg-dark-tertiary-container/40 text-light-tertiary dark:text-dark-tertiary"
	case "del":
		return "bg-light-error-container/20 dark:bg-dark-error-container/40 text-light-error dark:text-dark-error"
	default:
		return "text-light-on-surface-variant dark:text-dark-on-surface-variant"
	}
}

func FileStatusClass(class string) string {
	switch class {
	case "a":
		return "text-success"
	case "m":
		return "ef-warning-on"
	default:
		return "text-light-on-surface-variant dark:text-dark-on-surface-variant"
	}
}

func OptionVariant(kind string) ui.ButtonVariant {
	switch {
	case strings.HasPrefix(kind, "allow"):
		return ui.ButtonPrimary
	case strings.HasPrefix(kind, "reject"):
		return ui.ButtonDanger
	default:
		return ui.ButtonSecondary
	}
}

func ToastIcon(level string) string {
	if level == "error" {
		return "error"
	}
	return "check_circle"
}

func diffNumber(line DiffLine) string {
	if line.New > 0 {
		return strconv.Itoa(line.New)
	}
	if line.Old > 0 {
		return strconv.Itoa(line.Old)
	}
	return ""
}

func diffSign(op string) string {
	switch op {
	case "add":
		return "+"
	case "del":
		return "-"
	default:
		return " "
	}
}

func Clock(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.Format("15:04:05")
}

func PlanEntries(it StreamItem) []PlanEntry {
	if len(it.Plan) > 0 {
		return it.Plan
	}
	out := make([]PlanEntry, 0, len(it.Lines))
	for _, line := range it.Lines {
		status := "pending"
		content := strings.TrimSpace(line)
		if strings.HasPrefix(content, "[") {
			if end := strings.Index(content, "]"); end > 0 {
				status = strings.TrimSpace(content[1:end])
				content = strings.TrimSpace(content[end+1:])
			}
		}
		priority := ""
		if strings.HasSuffix(content, ")") {
			if open := strings.LastIndex(content, " ("); open > 0 {
				priority = strings.TrimSuffix(content[open+2:], ")")
				content = strings.TrimSpace(content[:open])
			}
		}
		out = append(out, PlanEntry{Status: status, Content: content, Priority: priority})
	}
	return out
}

func SessionTag(it StreamItem) string {
	if strings.TrimSpace(it.StageName) != "" {
		return it.StageName
	}
	return it.Session
}

func itemDataKind(it StreamItem) string {
	if it.Level == "error" {
		return "error"
	}
	return it.Kind
}

func FilterKind(it StreamItem) string {
	switch it.Kind {
	case "thought":
		return "thinking"
	case "tool":
		return "tools"
	case "notice":
		return "events"
	default:
		return ""
	}
}

func StageStateDotClass(state string) string {
	switch state {
	case "done":
		return "bg-success"
	case "current":
		return "bg-endfield-volt"
	default:
		return "bg-light-outline dark:bg-dark-outline"
	}
}

func StageStateTextClass(state string) string {
	switch state {
	case "done":
		return "text-light-on-surface dark:text-dark-on-surface"
	case "current":
		return "ef-accent-on"
	default:
		return "text-light-on-surface-variant dark:text-dark-on-surface-variant"
	}
}

func StageStateLabel(state string) string {
	switch state {
	case "done":
		return "DONE"
	case "current":
		return "NOW"
	default:
		return "NEXT"
	}
}

func ToolKindIcon(kind string) string {
	switch kind {
	case "read":
		return "description"
	case "edit":
		return "edit"
	case "execute":
		return "terminal"
	case "search":
		return "search"
	case "fetch":
		return "language"
	case "think":
		return "psychology"
	default:
		return "build"
	}
}

func ToolTarget(tool ToolView) string {
	if len(tool.Locations) > 0 && strings.TrimSpace(tool.Locations[0]) != "" {
		return tool.Locations[0]
	}
	if strings.TrimSpace(tool.Title) != "" {
		return tool.Title
	}
	if strings.TrimSpace(tool.Name) != "" {
		return tool.Name
	}
	return "tool"
}

func ToolDiffTotals(tool ToolView) (int, int) {
	added, removed := 0, 0
	for _, diff := range tool.Diffs {
		for _, line := range diff.Lines {
			switch line.Op {
			case "add":
				added++
			case "del":
				removed++
			}
		}
	}
	return added, removed
}

func ToolStatusIcon(status string) string {
	switch status {
	case "completed":
		return "check"
	case "failed":
		return "close"
	default:
		return "progress_activity"
	}
}

func ToolStatusClass(status string) string {
	switch status {
	case "completed":
		return "text-success"
	case "failed":
		return "text-light-error dark:text-dark-error"
	default:
		return "ef-accent-on"
	}
}

func ThinkingLabel(it StreamItem) string {
	if it.Streaming {
		return "Thinking…"
	}
	duration := it.Time.Sub(it.Started)
	if duration <= 0 {
		duration = time.Second
	}
	seconds := max(int((duration+time.Second/2)/time.Second), 1)
	return fmt.Sprintf("Thought for %ds", seconds)
}

func NoticeIcon(level string) string {
	switch level {
	case "error":
		return "error"
	case "warning":
		return "warning"
	case "success", "completion":
		return "check_circle"
	case "session":
		return "groups"
	case "stage":
		return "flag"
	case "plan":
		return "checklist"
	case "verdict":
		return "gavel"
	default:
		return "info"
	}
}

func NoticeTextClass(level string) string {
	switch level {
	case "error":
		return "text-light-error dark:text-dark-error"
	case "warning":
		return "ef-warning-on"
	case "success":
		return "text-success"
	default:
		return "text-light-on-surface-variant dark:text-dark-on-surface-variant"
	}
}

func PlanIcon(status string) string {
	switch status {
	case "completed":
		return "check"
	case "in_progress":
		return "progress_activity"
	default:
		return "circle"
	}
}

func PlanClass(status string) string {
	switch status {
	case "completed":
		return "text-success"
	case "in_progress":
		return "ef-accent-on"
	default:
		return "text-light-on-surface-variant dark:text-dark-on-surface-variant"
	}
}

func VerdictTone(verdict string) string {
	switch strings.ToLower(verdict) {
	case "pass", "passed", "approve", "approved", "done":
		return "border-success text-success"
	case "fail", "failed", "reject", "rejected", "blocked":
		return "border-light-error dark:border-dark-error text-light-error dark:text-dark-error"
	default:
		return "border-endfield-volt ef-accent-on"
	}
}

var toolTargetKeys = []string{"path", "file_path", "filePath", "pattern", "query", "command", "url", "task", "prompt", "job"}

func ToolDisplay(it StreamItem) (string, string) {
	if it.Tool == nil {
		return "Tool", ""
	}
	return ToolDisplayLabel(*it.Tool)
}

func ToolDisplayLabel(tool ToolView) (string, string) {
	raw := strings.TrimSpace(fallback(tool.Name, tool.Title))
	label := toolVerb(tool, raw)
	target := ""
	if tool.Kind == "execute" {
		target = strings.TrimSpace(tool.Command)
	}
	if target == "" {
		target = toolArgumentTarget(tool.Input)
	}
	if target == "" {
		target = ToolTarget(tool)
	}
	target = strings.TrimSpace(target)
	candidates := []string{label}
	if name := strings.TrimSpace(tool.Name); name != "" {
		candidates = append(candidates, name, stripMCPPrefix(name))
	}
	for _, candidate := range candidates {
		if target != "" && strings.EqualFold(target, candidate) {
			target = ""
			break
		}
	}
	return label, Truncate(target, 120)
}

func ToolDisplayName(name string) string {
	return stripMCPPrefix(strings.TrimSpace(name))
}

func stripMCPPrefix(name string) string {
	rest, ok := strings.CutPrefix(name, "mcp_")
	if !ok {
		return name
	}
	if _, after, ok := strings.Cut(rest, "_"); ok {
		return after
	}
	return rest
}

func toolVerb(tool ToolView, name string) string {
	if strings.HasPrefix(name, "mcp_") {
		return mcpToolVerb(stripMCPPrefix(name))
	}
	if tool.Kind == "" || tool.Kind == "other" {
		return mcpToolVerb(name)
	}
	switch tool.Kind {
	case "read":
		return "Read"
	case "edit":
		return "Edited"
	case "execute":
		return "Ran"
	case "search":
		return "Searched"
	case "fetch":
		return "Fetched"
	case "think":
		return "Thought about"
	default:
		if strings.Contains(name, "mcp_") {
			return mcpToolVerb(stripMCPPrefix(name))
		}
		return HumanizeLabel(fallback(ToolKindLabel(tool.Kind, tool.Name, tool.Title), "Tool"))
	}
}

func mcpToolVerb(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "ls", "workflow_ls", "glob_files", "find":
		return "Listed"
	case "grep", "grep_search", "workflow_grep", "web_search", "ollama_web_search", "get_search_content", "code_symbols", "code_callers", "code_callees", "code_definition", "code_impact", "get_symbols":
		return "Searched"
	case "read", "read_file", "workflow_read", "workflow_handoff_read":
		return "Read"
	case "bash":
		return "Ran"
	case "edit", "write", "apply_patch":
		return "Edited"
	case "web_fetch", "fetch_content", "ollama_web_fetch":
		return "Fetched"
	case "discover_worker":
		return "Delegated to scout"
	case "implement_worker":
		return "Delegated to implementer"
	case "refine_worker":
		return "Delegated refinement"
	case "ops_worker":
		return "Delegated to technician"
	case "worker_wait":
		return "Waited on worker"
	case "workflow_handoff":
		return "Handoff"
	default:
		return HumanizeLabel(name)
	}
}

func toolArgumentTarget(input string) string {
	input = strings.TrimSpace(input)
	if input == "" {
		return ""
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(input), &payload); err != nil {
		return ""
	}
	if nested, ok := payload["arguments"].(map[string]any); ok {
		payload = nested
	}
	for _, key := range toolTargetKeys {
		value, ok := payload[key]
		if !ok {
			continue
		}
		text := strings.TrimSpace(fmt.Sprint(value))
		if text == "" || text == "<nil>" {
			continue
		}
		return text
	}
	return ""
}

func ActivityText(label string) string {
	label = strings.TrimSpace(label)
	switch label {
	case "Waiting for you":
		return "for your input"
	case "Running checks":
		return "checks"
	case "Idle — send a follow-up":
		return "send a follow-up"
	}
	if rest, ok := strings.CutPrefix(label, "Running "); ok {
		return stripMCPPrefix(strings.TrimSpace(rest))
	}
	if rest, ok := strings.CutPrefix(label, "Completed in "); ok {
		if rest == "—" {
			return "just now"
		}
		return "in " + rest
	}
	if rest, ok := strings.CutPrefix(label, "Failed after "); ok {
		return "after " + rest
	}
	return label
}

func HumanizeLabel(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	value = strings.ReplaceAll(value, "_", " ")
	if value == "" {
		return ""
	}
	return strings.ToUpper(value[:1]) + value[1:]
}

func HumanizeEventType(value string) string {
	return HumanizeLabel(strings.TrimSpace(value))
}

// ImageAlt says whose image it is, for those who cannot see it.
func ImageAlt(it StreamItem) string {
	if it.Meta == "user" {
		return "An image you sent"
	}
	return "An image the model was shown, " + it.Meta
}
