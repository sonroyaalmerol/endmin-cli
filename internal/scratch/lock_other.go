//go:build !unix && !windows

package scratch

import "os"

const ownerLocksSupported = false

func lockFile(*os.File) (bool, error) {
	return true, nil
}
