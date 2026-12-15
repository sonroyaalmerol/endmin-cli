package base

import (
	"net"
	"runtime"
)

// BridgeNetwork reports the network to dial for a bridge endpoint. Windows uses
// loopback TCP with a host:port endpoint; Unix hosts use a filesystem socket
// unless the endpoint already looks like a host:port pair.
func BridgeNetwork(addr string) string {
	if runtime.GOOS == "windows" {
		return "tcp"
	}
	if _, _, err := net.SplitHostPort(addr); err == nil {
		return "tcp"
	}
	return "unix"
}
