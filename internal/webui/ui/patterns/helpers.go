package patterns

func coalesce(val, fallback string) string {
	if val == "" {
		return fallback
	}
	return val
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
