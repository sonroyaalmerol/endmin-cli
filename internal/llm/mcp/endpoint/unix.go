//go:build unix

package endpoint

import (
	"errors"
	"net"
	"os"
	"path/filepath"
)

// bridgeDirPattern leaves out the binary name, so a command that kills a build
// of it by path, such as pkill -f /tmp/endmin-cli, spares the bridges.
const bridgeDirPattern = "endmin-tools-"

// longestParent leaves room for the names below it: macOS takes socket paths
// of up to 103 bytes.
const longestParent = 65

// listen creates a Unix domain socket inside a private temporary
// directory. Filesystem permissions (0o700 dir) are the only access control
// needed, so the token is generated but the path check is authoritative.
func listen(token string) (*Endpoint, error) {
	parent := os.TempDir()
	if len(parent) > longestParent {
		parent = "/tmp"
	}
	dir, err := os.MkdirTemp(parent, bridgeDirPattern)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	path := filepath.Join(dir, "bridge.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	return &Endpoint{dir: dir, Path: path, Token: token, Listener: ln}, nil
}
