package client

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/wire"
)

// Stop asks the daemon dial reaches to stop, without saying hello first, so
// it stops a daemon of any version, and waits until it no longer answers.
func Stop(ctx context.Context, dial func(context.Context) (net.Conn, error)) error {
	nc, err := dial(ctx)
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { closeQuietly(nc) })
	defer stop()
	frame, err := wire.Marshal(wire.Frame{ID: 1, Method: wire.Stop})
	if err != nil {
		closeQuietly(nc)
		return err
	}
	if _, err := nc.Write(frame); err != nil {
		closeQuietly(nc)
		return err
	}
	var reply wire.Frame
	err = wire.NewDecoder(bufio.NewReader(nc)).Decode(&reply)
	closeQuietly(nc)
	if err == nil && reply.Error != nil {
		return reply.Error
	}
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
		return err
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		probe, err := dial(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return nil
		}
		closeQuietly(probe)
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// closeQuietly closes a link that served its purpose; a failure to close it
// changes nothing for the caller.
func closeQuietly(c io.Closer) {
	if err := c.Close(); err != nil {
		return
	}
}
