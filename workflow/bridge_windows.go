//go:build windows

package workflow

// listenBridge creates a loopback TCP listener. Windows has no Unix domain
// socket support in the standard library, so the endpoint is published as a
// "host:port" address and access control rests entirely on the token that must
// be the first line of every connection.
func listenBridge() (*bridge, error) {
	return listenBridgeTCP()
}
