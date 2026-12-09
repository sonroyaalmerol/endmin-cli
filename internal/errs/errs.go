package errs

import (
	"errors"
	"io"
	"net"
	"os"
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

func Join(errp *error, fn func() error) {
	*errp = errors.Join(*errp, fn())
}
