package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/dashboard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// DaemonStatus is what the daemon says of itself.
type DaemonStatus struct {
	Version   string
	AgentDir  string
	Socket    string
	StartedAt time.Time
	Runs      int
	Screens   int
	WebURL    string
	Tailnet   string
	Service   string
}

// Daemon is the daemon a session runs in, as its slash commands see it.
type Daemon interface {
	Status(ctx context.Context) (DaemonStatus, error)
	Restart() error
	Stop() error
	Logs(lines int) (string, error)
}

// frontendEvent is an event a frontend sent, with whether it reached the
// daemon from this machine.
type frontendEvent struct {
	event view.Event
	local bool
}

const (
	defaultDaemonLogLines = 40
	maxDaemonLogLines     = 500
	daemonUsage           = "usage: /daemon [status|restart|stop|logs [N]]"
	daemonStopRemote      = "daemon stop is only allowed from a local connection"
	// daemonStopTimeout bounds how long /daemon stop waits to learn whether the
	// daemon runs as an installed service; the dialog opens either way.
	daemonStopTimeout = 500 * time.Millisecond
)

// daemonActionDelay lets the screen show its final frame before restart or
// stop takes the daemon away.
var daemonActionDelay = 100 * time.Millisecond

type daemonStatusMsg struct {
	st  DaemonStatus
	err error
}

type daemonLogsMsg struct {
	text  string
	lines int
	err   error
}

type daemonStopConfirmMsg struct {
	service string
}

func (a *App) daemonCommand(arg string) Cmd {
	if a.opts.Daemon == nil {
		a.notice("warning", "daemon management is unavailable in this session")
		return nil
	}
	fields := strings.Fields(arg)
	if len(fields) == 0 {
		return a.daemonPicker()
	}
	switch fields[0] {
	case "status":
		if len(fields) == 1 {
			return a.daemonStatusCmd()
		}
	case "logs":
		if len(fields) <= 2 {
			return a.daemonLogsCmd(fields[1:])
		}
	case "restart":
		if len(fields) == 1 {
			return a.daemonRestart()
		}
	case "stop":
		if len(fields) == 1 {
			return a.daemonStop()
		}
	}
	a.notice("warning", daemonUsage)
	return nil
}

func (a *App) daemonPicker() Cmd {
	stopDetail := "stop the daemon"
	if !a.lastEventLocal {
		stopDetail = "stop the daemon (local only)"
	}
	items := []DialogItem{
		{ID: "status", Label: "status", Detail: "show daemon status"},
		{ID: "logs", Label: "logs", Detail: "show recent daemon logs"},
		{ID: "restart", Label: "restart", Detail: "restart the daemon"},
		{ID: "stop", Label: "stop", Detail: stopDetail},
	}
	a.choose("Daemon", items, false, func(item DialogItem) Cmd {
		return a.daemonCommand(item.ID)
	})
	return nil
}

func (a *App) daemonStatusCmd() Cmd {
	d, ctx := a.opts.Daemon, a.ctx
	return func() Msg {
		st, err := d.Status(ctx)
		return daemonStatusMsg{st: st, err: err}
	}
}

func (a *App) daemonStatused(msg daemonStatusMsg) Cmd {
	if msg.err != nil {
		a.notice("error", "daemon: "+msg.err.Error())
		return nil
	}
	st := msg.st
	var rows []blockRow
	add := func(label, value string) {
		if value == "" {
			return
		}
		rows = append(rows, blockRow{mark: "•", label: label, value: value})
	}
	add("Version", st.Version)
	if !st.StartedAt.IsZero() {
		add("Uptime", dashboard.Duration(a.currentTime().Sub(st.StartedAt)))
	}
	add("Agent dir", st.AgentDir)
	add("Socket", st.Socket)
	add("Active runs", strconv.Itoa(st.Runs))
	add("Open screens", strconv.Itoa(st.Screens))
	add("Web UI", st.WebURL)
	add("Tailnet", st.Tailnet)
	add("Service", st.Service)
	a.tr.PushTable("Daemon", rows)
	return nil
}

func (a *App) daemonLogsCmd(args []string) Cmd {
	n := defaultDaemonLogLines
	if len(args) > 0 {
		parsed, err := strconv.Atoi(args[0])
		if err != nil || parsed <= 0 {
			a.notice("warning", "usage: /daemon logs [N]")
			return nil
		}
		n = parsed
	}
	if n > maxDaemonLogLines {
		n = maxDaemonLogLines
	}
	d := a.opts.Daemon
	return func() Msg {
		text, err := d.Logs(n)
		return daemonLogsMsg{text: text, lines: n, err: err}
	}
}

func (a *App) daemonLogged(msg daemonLogsMsg) {
	switch {
	case errors.Is(msg.err, os.ErrNotExist):
		a.notice("info", "no daemon log at "+a.daemonLogPath())
	case msg.err != nil:
		a.notice("error", "daemon logs: "+msg.err.Error())
	case strings.TrimSpace(msg.text) == "":
		a.notice("info", "the daemon log is empty")
	default:
		a.tr.add(view.Node{
			Kind:     view.Block,
			Label:    fmt.Sprintf("Daemon logs (last %d lines)", msg.lines),
			Children: []view.Node{{Kind: view.Code, Text: msg.text, Tone: view.Muted}},
		})
	}
}

func (a *App) daemonLogPath() string {
	if a.opts.AgentDir == "" {
		return "daemon.log"
	}
	return filepath.Join(a.opts.AgentDir, "daemon.log")
}

// daemonAction waits for the screen to show its final frame, then runs act.
func daemonAction(ctx context.Context, op string, act func() error) Cmd {
	return func() Msg {
		if daemonActionDelay > 0 {
			timer := time.NewTimer(daemonActionDelay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return nil
			case <-timer.C:
			}
		}
		if err := act(); err != nil {
			return actionErrMsg{op: op, err: err}
		}
		return nil
	}
}

func (a *App) daemonRestart() Cmd {
	a.notice("info", "restarting daemon; frontends will reconnect…")
	return daemonAction(a.parent, "daemon restart", a.opts.Daemon.Restart)
}

func (a *App) daemonStop() Cmd {
	if !a.lastEventLocal {
		a.notice("warning", daemonStopRemote)
		return nil
	}
	d, ctx := a.opts.Daemon, a.ctx
	return func() Msg {
		checkCtx, cancel := context.WithTimeout(ctx, daemonStopTimeout)
		defer cancel()
		st, err := d.Status(checkCtx)
		if err != nil {
			// The dialog still opens; only the auto-restart note is lost.
			return daemonStopConfirmMsg{}
		}
		return daemonStopConfirmMsg{service: st.Service}
	}
}

func (a *App) daemonStopConfirm(msg daemonStopConfirmMsg) Cmd {
	detail := "stop the daemon"
	if msg.service == "installed" {
		detail = "stop the daemon; as an installed service launchd/systemd may restart it"
	}
	items := []DialogItem{
		{ID: "stop", Label: "Stop daemon", Detail: detail},
		{ID: "cancel", Label: "Cancel"},
	}
	a.choose("Stop the daemon?", items, false, func(item DialogItem) Cmd {
		if item.ID != "stop" {
			return nil
		}
		// Another frontend may share this screen; a remote viewer cannot stop
		// the daemon that answered a local viewer's dialog.
		if !a.lastEventLocal {
			a.notice("warning", daemonStopRemote)
			return nil
		}
		a.notice("info", "stopping daemon…")
		a.effect(view.Quit, "", "")
		return daemonAction(a.parent, "daemon stop", a.opts.Daemon.Stop)
	})
	return nil
}
