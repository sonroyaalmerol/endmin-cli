package acptest

import (
	"net"
	"runtime"
)

// bridgeNetwork reports the network to dial for a bridge endpoint. Windows has
// no Unix domain sockets in the standard library, so the bridge is published on
// a loopback TCP port and addressed as "host:port". On other hosts an endpoint
// that parses as host:port is treated as TCP too, which is how a loopback bridge
// started on any platform is dialled.
func bridgeNetwork(addr string) string {
	if runtime.GOOS == "windows" {
		return "tcp"
	}
	if _, _, err := net.SplitHostPort(addr); err == nil {
		return "tcp"
	}
	return "unix"
}
