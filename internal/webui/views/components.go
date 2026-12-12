package views

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/webui/ui/primitives"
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

func PermissionOutcomeVariant(p PermissionCard) primitives.BadgeVariant {
	if p.Cancelled || p.Expired {
		return primitives.BadgeStatus
	}
	kind := permissionOptionKind(p)
	switch {
	case strings.HasPrefix(kind, "allow"):
		return primitives.BadgeSuccess
	case strings.HasPrefix(kind, "reject"):
		return primitives.BadgeError
	default:
		return primitives.BadgeStatus
	}
}

func ToolStatusBadgeVariant(status string) primitives.BadgeVariant {
	switch status {
	case "failed":
		return primitives.BadgeError
	case "in_progress", "pending":
		return primitives.BadgeNumeric
	case "completed":
		return primitives.BadgeSuccess
	default:
		return primitives.BadgeStatus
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
		return "text-warning"
	default:
		return "text-light-on-surface-variant dark:text-dark-on-surface-variant"
	}
}

func OptionVariant(kind string) primitives.ButtonVariant {
	switch {
	case strings.HasPrefix(kind, "allow"):
		return primitives.ButtonPrimary
	case strings.HasPrefix(kind, "reject"):
		return primitives.ButtonDanger
	default:
		return primitives.ButtonSecondary
	}
}

func ToastIcon(level string) string {
	if level == "error" {
		return "error"
	}
	return "check_circle"
}

func ToastTag(level string) string {
	if level == "error" {
		return "ERROR"
	}
	return "OK"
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
		return "text-endfield-volt"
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
		return "text-endfield-volt"
	}
}

func ThinkingLabel(it StreamItem) string {
	if it.Streaming {
		return "Thinking…"
	}
	duration := it.Time.Sub(it.Started)
	if duration < time.Second {
		duration = time.Second
	}
	return fmt.Sprintf("Thought for %ds", int(duration.Seconds()))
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
		return "text-warning"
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
		return "text-endfield-volt"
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
		return "border-endfield-volt text-endfield-volt"
	}
}
