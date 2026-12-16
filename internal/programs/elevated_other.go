//go:build !windows

package programs

import "os"

// elevated says whether this process runs as root.
func elevated() bool { return os.Geteuid() == 0 }
