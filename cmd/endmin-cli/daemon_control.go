package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/service"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/wire"
)

// maxDaemonLogRead bounds how much of the log /daemon logs reads from its end.
const maxDaemonLogRead = 64 * 1024

// daemonControl is the running daemon as /daemon sees it from inside it.
type daemonControl struct {
	version   string
	agentDir  string
	socket    string
	logPath   string
	startedAt time.Time
	runs      func() int
	screens   func() int
	webURL    func() string
	tailnet   func() *wire.Tailnet
	service   func() string
	restart   func()
	stop      func()

	restartOnce sync.Once
	stopOnce    sync.Once
}

func (c *daemonControl) Status(context.Context) (app.DaemonStatus, error) {
	return app.DaemonStatus{
		Version:   c.version,
		AgentDir:  c.agentDir,
		Socket:    c.socket,
		StartedAt: c.startedAt,
		Runs:      c.runs(),
		Screens:   c.screens(),
		WebURL:    c.webURL(),
		Tailnet:   daemonTailnetState(c.tailnet()),
		Service:   c.service(),
	}, nil
}

func daemonTailnetState(place *wire.Tailnet) string {
	if place == nil {
		return ""
	}
	switch {
	case place.Up:
		switch {
		case place.Name != "" && place.URL != "":
			return place.Name + " (" + place.URL + ")"
		case place.URL != "":
			return place.URL
		default:
			return place.Name
		}
	case place.LoginURL != "":
		return "sign in at " + place.LoginURL
	default:
		return "connecting"
	}
}

func (c *daemonControl) Restart() error {
	c.restartOnce.Do(func() {
		c.restart()
	})
	return nil
}

func (c *daemonControl) Stop() error {
	c.stopOnce.Do(func() {
		c.stop()
	})
	return nil
}

// Logs returns the last lines of the daemon log, reading only its tail.
func (c *daemonControl) Logs(lines int) (out string, err error) {
	f, err := os.Open(c.logPath)
	if err != nil {
		return "", err
	}
	defer base.JoinErr(&err, f.Close)
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := info.Size()
	if size == 0 || lines <= 0 {
		return "", nil
	}
	var offset int64
	if size > maxDaemonLogRead {
		offset = size - maxDaemonLogRead
	}
	buf := make([]byte, size-offset)
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	buf = buf[:n]
	if offset > 0 {
		// Drop the partial line the tail began in.
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			return "", nil
		}
		buf = buf[i+1:]
	}
	buf = bytes.TrimSuffix(buf, []byte("\n"))
	if len(buf) == 0 {
		return "", nil
	}
	all := strings.Split(string(buf), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n"), nil
}

// daemonServiceState says how the daemon is installed as a service here.
func daemonServiceState(agentDir string) string {
	s := service.Daemon{AgentDir: agentDir}
	if !s.Possible() {
		return ""
	}
	if s.Installed() {
		return "installed"
	}
	return "not installed"
}
