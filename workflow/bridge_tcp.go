//go:build windows || (!unix && !windows)

package workflow

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"net"
)

func listenBridgeTCP() (*bridge, error) {
	token, err := base.RandomHex(16)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	return &bridge{path: ln.Addr().String(), token: token, ln: ln}, nil
}
