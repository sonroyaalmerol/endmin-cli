package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sonroyaalmerol/snry-agy/core"
	"github.com/sonroyaalmerol/snry-agy/rpc"
	"github.com/sonroyaalmerol/snry-agy/workflow"
)

var version = "dev"

type stringList []string

func (s *stringList) String() string {
	return strings.Join(*s, ",")
}

func (s *stringList) Set(value string) error {
	*s = append(*s, value)
	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "mcp-bridge":
			return runBridge(args[1:])
		case "version":
			fmt.Println("snry-agy " + version)
			return nil
		case "help", "-h", "--help":
			usage()
			return nil
		}
	}
	return runServe(args)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: snry-agy [flags]")
	fmt.Fprintln(os.Stderr, "       snry-agy mcp-bridge --socket <path>")
	fmt.Fprintln(os.Stderr, "       snry-agy version")
}

func runServe(args []string) error {
	flags := flag.NewFlagSet("snry-agy", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	agyPath := flags.String("agy", "", "path to the agy binary")
	agentDir := flags.String("agent-dir", "", "agent state directory")
	model := flags.String("model", "", "default model")
	effort := flags.String("effort", "", "default effort level")
	permissionTimeout := flags.Duration("permission-timeout", 0, "permission response timeout")
	cancelGrace := flags.Duration("cancel-grace", 0, "cancel grace period")
	fileSystem := flags.Bool("fs", false, "advertise ACP file system capabilities")
	logLevel := flags.String("log-level", "info", "log level: debug, info, warn or error")
	var addDirs stringList
	flags.Var(&addDirs, "add-dir", "additional working directory (repeatable)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	logger, err := newLogger(*logLevel)
	if err != nil {
		return err
	}
	options := []core.Option{core.WithLogger(logger)}
	stringOption := func(value string, apply func(string) core.Option) {
		if value != "" {
			options = append(options, apply(value))
		}
	}
	durationOption := func(value time.Duration, apply func(time.Duration) core.Option) {
		if value > 0 {
			options = append(options, apply(value))
		}
	}
	stringOption(*agyPath, core.WithAgyPath)
	stringOption(*agentDir, core.WithAgentDir)
	stringOption(*model, core.WithModel)
	stringOption(*effort, core.WithEffort)
	durationOption(*permissionTimeout, core.WithPermissionTimeout)
	durationOption(*cancelGrace, core.WithCancelGrace)
	if len(addDirs) > 0 {
		options = append(options, core.WithAddDirs(addDirs...))
	}
	if *fileSystem {
		options = append(options, core.WithFileSystem(true))
	}
	c, err := core.New(options...)
	if err != nil {
		return err
	}
	closeCore := func() {
		if closeErr := c.Close(context.Background()); closeErr != nil {
			logger.Warn("snry-agy: close core", "error", closeErr)
		}
	}
	defer closeCore()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- rpc.Serve(ctx, os.Stdin, os.Stdout, c)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		closeCore()
		select {
		case err := <-done:
			return err
		case <-time.After(2 * time.Second):
			return nil
		}
	}
}

func runBridge(args []string) error {
	flags := flag.NewFlagSet("mcp-bridge", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	socket := flags.String("socket", "", "bridge unix socket path")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *socket == "" {
		return errors.New("mcp-bridge: --socket is required")
	}
	token := os.Getenv(workflow.BridgeTokenEnv)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return workflow.RunBridge(ctx, *socket, token, os.Stdin, os.Stdout)
}

func newLogger(level string) (*slog.Logger, error) {
	var parsed slog.Level
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "", "info":
		parsed = slog.LevelInfo
	case "debug":
		parsed = slog.LevelDebug
	case "warn", "warning":
		parsed = slog.LevelWarn
	case "error":
		parsed = slog.LevelError
	default:
		return nil, fmt.Errorf("unknown log level: %s", level)
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: parsed})), nil
}
