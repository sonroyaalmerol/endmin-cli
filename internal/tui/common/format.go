package common

import (
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"strconv"
	"strings"
)

const agyDriverName = "agy"

func FormatTokens(n int) string {
	if n < 1000 {
		return strconv.Itoa(n)
	}
	switch {
	case n < 10000:
		return trimZero(fmt.Sprintf("%.1fk", float64(n)/1000))
	case n < 1000000:
		return fmt.Sprintf("%dk", n/1000)
	default:
		return trimZero(fmt.Sprintf("%.1fM", float64(n)/1000000))
	}
}

func trimZero(s string) string {
	return strings.Replace(s, ".0", "", 1)
}

func ShortenHome(path, home string) string {
	if home == "" {
		return path
	}
	home = strings.TrimSuffix(home, "/")
	if path == home {
		return "~"
	}
	if strings.HasPrefix(path, home+"/") {
		return "~" + strings.TrimPrefix(path, home)
	}
	return path
}

func ProviderModelLabel(model, driver string) string {
	if model == "" {
		return "no model"
	}
	if index := strings.Index(model, "/"); index > 0 {
		return "(" + model[:index] + ") " + model[index+1:]
	}
	if driver == agyDriverName || spec.IsAntigravity(model) {
		return "(" + spec.DriverProvider + ") " + model
	}
	return model
}
