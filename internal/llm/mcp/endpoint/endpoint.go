// Package endpoint owns the private listener for an agent's MCP bridge.
package endpoint

import (
	"errors"
	"net"
	"os"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

type Endpoint struct {
	net.Listener
	Path  string
	Token string
	dir   string
}

func Listen() (*Endpoint, error) {
	token, err := base.RandomHex(16)
	if err != nil {
		return nil, err
	}
	return listen(token)
}

func (e *Endpoint) Close() error {
	err := base.IgnoreClosed(e.Listener.Close())
	if e.dir != "" {
		return errors.Join(err, os.RemoveAll(e.dir))
	}
	return err
}
