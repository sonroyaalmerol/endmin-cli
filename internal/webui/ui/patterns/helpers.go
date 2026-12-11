package patterns

func coalesce(val, fallback string) string {
	if val == "" {
		return fallback
	}
	return val
}

func cardMetaClass(p CardProps) string {
	base := "font-mono text-label-sm tabular-nums uppercase "
	if p.Variant == CardAction {
		return base + "text-light-on-surface dark:text-dark-on-surface"
	}
	switch p.MetaTone {
	case "warning":
		return base + "text-warning"
	case "error":
		return base + "text-light-error dark:text-dark-error"
	case "success":
		return base + "text-success"
	default:
		return base + "text-light-tertiary dark:text-dark-tertiary"
	}
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
