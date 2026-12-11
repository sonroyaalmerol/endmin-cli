package primitives

import "strconv"

func coalesce(val, fallback string) string {
	if val == "" {
		return fallback
	}
	return val
}

func intToStr(v, fallback int) string {
	if v == 0 {
		return strconv.Itoa(fallback)
	}
	return strconv.Itoa(v)
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
