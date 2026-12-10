//go:build !linux

package worker

import (
	"errors"
	"net"
)

func peerUID(net.Conn) (int, error) {
	return 0, errors.New(AskpassUnsupported)
}
