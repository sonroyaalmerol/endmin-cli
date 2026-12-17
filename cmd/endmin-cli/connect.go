package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/client"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/desktop"
)

// startWait is how long a frontend waits for a daemon it started to answer.
const startWait = 30 * time.Second

func dialer(agentDir string) func(context.Context) (net.Conn, error) {
	sock := socketPath(agentDir)
	return func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}
}

// connect links to the daemon of agentDir, starting one when none answers.
func connect(ctx context.Context, agentDir, name string) (*client.Client, error) {
	opts := client.Options{Dial: dialer(agentDir), Name: name}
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
	if err := flags.Parse(args); err != nil {
		return err
	}
	agentDir, err := resolveAgentDir(*dir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), startWait+5*time.Second)
	defer cancel()
	c, err := connect(ctx, agentDir, "web")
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
