//go:build unix

package core

import (
	"errors"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"net"
	"os"
	"path/filepath"
)

// bridgeDirPattern leaves out the binary name, so a command that kills a build
// of it by path, such as pkill -f /tmp/endmin-cli, spares the bridges.
const bridgeDirPattern = "endmin-tools-"

// listenBridge creates a Unix domain socket inside a private temporary
// directory. Filesystem permissions (0o700 dir) are the only access control
// needed, so the token is generated but the path check is authoritative.
func listenBridge() (*bridge, error) {
	dir, err := os.MkdirTemp("", bridgeDirPattern)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	token, err := base.RandomHex(16)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	path := filepath.Join(dir, "bridge.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	return &bridge{dir: dir, path: path, token: token, ln: ln}, nil
}
