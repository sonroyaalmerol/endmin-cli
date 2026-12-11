package views

import (
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/webui/ui/primitives"
)

func StatusDotClass(status string) string {
	switch status {
	case "running":
		return "bg-endfield-volt animate-pulse"
	case "failed":
		return "bg-light-error dark:bg-dark-error"
	case "idle":
		return "bg-success"
	default:
		return "bg-light-outline dark:bg-dark-outline"
	}
}

func BadgeVariantForStatus(status string) primitives.BadgeVariant {
	switch status {
	case "failed":
		return primitives.BadgeError
	case "running":
		return primitives.BadgeNumeric
	case "completed", "idle", "done":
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

func itemDataKind(it StreamItem) string {
	if it.Level == "error" {
		return "error"
	}
	return it.Kind
}
