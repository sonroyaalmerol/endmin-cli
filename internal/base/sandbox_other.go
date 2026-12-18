//go:build (!linux && !darwin && !windows) || (linux && !amd64 && !arm64)

package base

import "errors"

func runRestricted(string, []string, string, bool) (int, error) {
	return 0, errors.New("native sandbox unavailable on this platform")
}
