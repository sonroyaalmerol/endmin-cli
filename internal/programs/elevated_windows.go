package programs

import "golang.org/x/sys/windows"

// elevated says whether this process runs as administrator.
func elevated() bool { return windows.GetCurrentProcessToken().IsElevated() }
