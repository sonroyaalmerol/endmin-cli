package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/client"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/desktop"
)

const remoteUsage = "use the daemon of another machine: its name on your tailnet, or host:port"

// startWait is how long a frontend waits for a daemon it started to answer.
const startWait = 30 * time.Second

func dialer(agentDir string) func(context.Context) (net.Conn, error) {
	sock := socketPath(agentDir)
	return func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}
}

// where is the daemon a frontend goes to: that of an agent directory of this
// machine, or one on another machine.
type where struct {
	agentDir string
	remote   string
}

// connectRemote links to the daemon of another machine, which this one
// reaches over its own Tailscale or any other network.
func connectRemote(ctx context.Context, host, name string, logger *slog.Logger) (*client.Client, error) {
	addr := host
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(wire.Port))
	}
	c, err := client.Dial(ctx, client.Options{Name: name, Compress: true, Logger: logger, Dial: func(ctx context.Context) (net.Conn, error) {
		d := net.Dialer{Timeout: 15 * time.Second}
		return d.DialContext(ctx, "tcp", addr)
	}})
	switch {
	case err == nil:
		return c, nil
	case errors.Is(err, wire.ErrVersion):
		return nil, fmt.Errorf("%w; update endmin-cli here or on %s", err, host)
	case errors.Is(err, wire.ErrDisconnected):
		return nil, fmt.Errorf("%s hung up: your tailnet login may not be allowed in; see tailscale.allow there", host)
	}
	return nil, fmt.Errorf("reach the daemon on %s: %w", addr, err)
}

// connect links to the daemon at to, starting one when none answers on this
// machine.
func connect(ctx context.Context, to where, name string, logger *slog.Logger) (*client.Client, error) {
	if to.remote != "" {
		return connectRemote(ctx, to.remote, name, logger)
	}
	agentDir := to.agentDir
	opts := client.Options{Dial: dialer(agentDir), Name: name, Logger: logger}
	c, err := client.Dial(ctx, opts)
	if err == nil {
		return c, nil
	}
	if errors.Is(err, wire.ErrVersion) {
		// The daemon is of another release, such as the one before an update:
		// it makes way for one of this release.
		if err := client.Stop(ctx, opts.Dial); err != nil {
			return nil, fmt.Errorf("stop the daemon of another release: %w", err)
		}
	}
	if err := startDaemon(agentDir); err != nil {
		return nil, fmt.Errorf("start the daemon: %w", err)
	}
	deadline := time.Now().Add(startWait)
	for {
		c, err = client.Dial(ctx, opts)
		if err == nil {
			return c, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the daemon did not answer within %s; see %s: %w", startWait, socketPath(agentDir)+" and daemon.log", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// startDaemon starts a daemon that outlives this process.
func startDaemon(agentDir string) (err error) {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return err
	}
	logFile, err := daemonLog(agentDir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, logFile.Close()) }()
	cmd := exec.Command(exe, "daemon", "--agent-dir", agentDir)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.Dir = agentDir
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// reach links to a daemon that runs already, without starting one.
func reach(args []string, name string) (*client.Client, error) {
	flags := flag.NewFlagSet("endmin-cli daemon "+name, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	dir := flags.String("agent-dir", "", "agent state directory")
	if err := flags.Parse(args); err != nil {
		return nil, err
	}
	agentDir, err := resolveAgentDir(*dir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := client.Dial(ctx, client.Options{Dial: dialer(agentDir), Name: name})
	if err != nil {
		return nil, fmt.Errorf("no daemon answers for %s: %w", agentDir, err)
	}
	return c, nil
}

func daemonStatus(args []string, out io.Writer) (err error) {
	c, err := reach(args, "status")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, c.Close()) }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Watch(ctx, wire.TopicRuns, ""); err != nil {
		return err
	}
	if err := c.Watch(ctx, wire.TopicConfig, ""); err != nil {
		return err
	}
	hello := c.Hello()
	place := c.Config().Tailnet
	defer func() {
		if err != nil || place == nil {
			return
		}
		switch {
		case place.Up:
			_, err = fmt.Fprintf(out, "tailnet: %s\n  web UI: %s\n  terminal: endmin-cli --remote %s\n", place.Name, place.URL, place.Name)
		case place.LoginURL != "":
			_, err = fmt.Fprintf(out, "tailnet: sign in at %s\n", place.LoginURL)
		default:
			_, err = fmt.Fprintln(out, "tailnet: connecting")
		}
	}()
	_, err = fmt.Fprintf(out, "running for %s\nrelease: %s\nweb UI: %s\nruns: %d\n", hello.AgentDir, hello.Build, webURL(c), len(c.Runs()))
	return err
}

func stopDaemon(args []string) error {
	flags := flag.NewFlagSet("endmin-cli daemon stop", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	dir := flags.String("agent-dir", "", "agent state directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	agentDir, err := resolveAgentDir(*dir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return client.Stop(ctx, dialer(agentDir))
}

// runWeb opens the daemon's web UI in the browser, starting the daemon
// when none runs.
func runWeb(args []string) (err error) {
	flags := flag.NewFlagSet("endmin-cli web", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	dir := flags.String("agent-dir", "", "agent state directory")
	remote := flags.String("remote", "", remoteUsage)
	if err := flags.Parse(args); err != nil {
		return err
	}
	agentDir, err := resolveAgentDir(*dir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), startWait+5*time.Second)
	defer cancel()
	c, err := connect(ctx, where{agentDir: agentDir, remote: *remote}, "web", nil)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, c.Close()) }()
	if err := c.Watch(ctx, wire.TopicConfig, ""); err != nil {
		return err
	}
	link := webURL(c)
	if _, err := fmt.Fprintln(os.Stdout, link); err != nil {
		return err
	}
	return desktop.OpenURL(ctx, link)
}

func webURL(c *client.Client) string {
	if place := c.Config().Tailnet; !c.Local() && place != nil && place.URL != "" {
		return place.URL
	}
	addr := "127.0.0.1:7878"
	for _, entry := range c.Config().Settings {
		if entry.Key == "web.addr" && entry.Value != "" {
			addr = entry.Value
		}
	}
	host, port, err := net.SplitHostPort(addr)
	if err == nil && (host == "" || host == "0.0.0.0" || host == "::") {
		addr = net.JoinHostPort("127.0.0.1", port)
	}
	return "http://" + strings.TrimPrefix(addr, "http://")
}
