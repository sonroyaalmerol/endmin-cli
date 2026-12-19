//go:build !unix

package endpoint

import (
	"net"
)

func listen(token string) (*Endpoint, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	return &Endpoint{Path: ln.Addr().String(), Token: token, Listener: ln}, nil
}
