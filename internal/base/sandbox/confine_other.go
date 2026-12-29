//go:build !linux || (!amd64 && !arm64)

package sandbox

import "errors"

// Enforced says whether this system can hold commands to a Policy.
func Enforced() bool { return false }

func runConfined(string, []string, Policy) error {
	return errors.New("no sandbox policy on this platform")
}
