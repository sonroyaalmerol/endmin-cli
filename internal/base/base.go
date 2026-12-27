// Package base holds the small helpers every package shares: errors, IDs,
// backoff, text clipping, buffer pools, JSON without remade options and the
// replay of a history before live values. Larger subjects are its subpackages.
package base

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"runtime/debug"
	"sync"
)

func LazyRegexp(expr string) func() *regexp.Regexp {
	return sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(expr) })
}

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
