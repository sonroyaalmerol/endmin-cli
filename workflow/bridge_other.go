//go:build !unix && !windows

package workflow

// listenBridge creates a loopback TCP listener: this platform has neither Unix
// domain sockets nor Win32 APIs, so access control rests on the bridge token.
func listenBridge() (*bridge, error) {
	return listenBridgeTCP()
}
