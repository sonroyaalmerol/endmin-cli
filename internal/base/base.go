// Package base holds the low-level primitives shared across endmin-cli:
// atomic files, file locks, path guards, ignore rules, IDs, error helpers, the
// pub/sub bus, scratch directories, the network guard and the workflow
// database.
package base

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime/debug"
)

func IgnoreClosed(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrClosed) || errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

func JoinErr(errp *error, fn func() error) {
	*errp = errors.Join(*errp, fn())
}

func Recover(report func(error)) {
	r := recover()
	if r == nil {
		return
	}
	if report == nil {
		return
	}
	report(fmt.Errorf("panic: %v\n%s", r, debug.Stack()))
}

func RandomHex(nbytes int) (string, error) {
	raw := make([]byte, nbytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}
