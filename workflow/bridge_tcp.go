//go:build windows || (!unix && !windows)

package workflow

import (
	"net"

	"github.com/sonroyaalmerol/endmin-cli/internal/idgen"
)

func listenBridgeTCP() (*bridge, error) {
	token, err := idgen.RandomHex(16)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	return &bridge{path: ln.Addr().String(), token: token, ln: ln}, nil
}
