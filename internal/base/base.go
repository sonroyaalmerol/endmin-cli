// Package base holds the small helpers every package shares: errors, IDs,
// backoff, text clipping, buffer pools, JSON without remade options and the
// replay of a history before live values. Larger subjects are its subpackages.
package base

import (
	"crypto/rand"
	"encoding/hex"
	jsonv1 "encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
)

var reusedJSONV1Options = jsonv1.DefaultOptionsV1()

func Unmarshal(data []byte, v any) error {
	return jsonv2.Unmarshal(data, v, reusedJSONV1Options)
}

func Marshal(v any) ([]byte, error) {
	return jsonv2.Marshal(v, reusedJSONV1Options)
}

func BridgeNetwork(addr string) string {
	if runtime.GOOS == "windows" {
		return "tcp"
	}
	if _, _, err := net.SplitHostPort(addr); err == nil {
		return "tcp"
	}
	return "unix"
}

func CompareVersions(a, b string) int {
	aparts, bparts := strings.Split(a, "."), strings.Split(b, ".")
	for index := range min(len(aparts), len(bparts)) {
		aPart, aErr := strconv.Atoi(aparts[index])
		bPart, bErr := strconv.Atoi(bparts[index])
		if aErr != nil || bErr != nil {
			return 0
		}
		if aPart != bPart {
			if aPart > bPart {
				return 1
			}
			return -1
		}
	}
	return 0
}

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
