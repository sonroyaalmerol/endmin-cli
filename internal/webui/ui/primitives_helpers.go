package ui

import "strconv"

func intToStr(v, fallback int) string {
	if v == 0 {
		return strconv.Itoa(fallback)
	}
	return strconv.Itoa(v)
}
