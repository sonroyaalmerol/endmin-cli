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

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/errs"
	"github.com/sonroyaalmerol/endmin-cli/rpc"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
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
		if _, writeErr := fmt.Fprintln(os.Stderr, err); writeErr != nil {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "mcp-bridge":
			return runBridge(args[1:])
		case "workflow":
			return runWorkflow(args[1:])
		case "version":
			return printVersion()
		case "help", "-h", "--help":
			return usage()
		}
	}
	return runServe(args)
}

func printVersion() error {
	_, err := fmt.Fprintln(os.Stdout, "endmin-cli "+version)
	return err
}

func usage() error {
	_, err := fmt.Fprintln(os.Stderr, "usage: endmin-cli [flags]\n       endmin-cli mcp-bridge --socket <path>\n       endmin-cli workflow export [--all] [--knowledge] [--agent-dir <path>] <run-id> <dir>\n       endmin-cli workflow ls [--agent-dir <path>] <vpath>\n       endmin-cli workflow cat [--agent-dir <path>] <vpath>\n       endmin-cli version\n\nflags:\n  --driver agy|acp|api     primary driver (default: $ENDMIN_DRIVER, the workflow-models.json driver, then agy)\n  --driver-command <cmd>   command the acp driver runs (default: $ENDMIN_DRIVER_COMMAND)")
	return err
}

const (
	driverAgy = "agy"
	driverACP = "acp"
	driverAPI = "api"

	driverEnv        = "ENDMIN_DRIVER"
	driverCommandEnv = "ENDMIN_DRIVER_COMMAND"
)

func resolveDriver(flagValue string, lookup func(string) string, configDriver string) string {
	if value := strings.TrimSpace(flagValue); value != "" {
		return value
	}
	if lookup != nil {
		if value := strings.TrimSpace(lookup(driverEnv)); value != "" {
			return value
		}
	}
	if value := strings.TrimSpace(configDriver); value != "" {
		return value
	}
	return driverAgy
}

func resolveDriverCommand(flagValue string, lookup func(string) string) string {
	if value := strings.TrimSpace(flagValue); value != "" {
		return value
	}
	if lookup != nil {
		return strings.TrimSpace(lookup(driverCommandEnv))
	}
	return ""
}

func driverOption(name, command, agyPath string) (core.Option, error) {
	switch name {
	case driverAgy:
		return core.WithDriver(core.AgyDriver(agyPath)), nil
	case driverACP:
		fields := strings.Fields(command)
		if len(fields) == 0 {
			return nil, errors.New("driver acp: --driver-command is required")
		}
		return core.WithDriver(core.ACPDriver(fields[0], fields[1:]...)), nil
	case driverAPI:
		return core.WithDriver(core.APIDriver(core.APIOptions{})), nil
	default:
		return nil, fmt.Errorf("driver %q: unknown; use %s, %s or %s", name, driverAgy, driverACP, driverAPI)
	}
}

func runServe(args []string) (err error) {
	flags := flag.NewFlagSet("endmin-cli", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	agyPath := flags.String("agy", "", "path to the agy binary")
	driverName := flags.String("driver", "", "primary driver: agy, acp or api")
	driverCommand := flags.String("driver-command", "", "command the acp driver runs")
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
	agentDirPath := strings.TrimSpace(*agentDir)
	if agentDirPath == "" {
		agentDirPath, err = core.DefaultAgentDir()
		if err != nil {
			return err
		}
	}
	configDriver := ""
	if strings.TrimSpace(*driverName) == "" && strings.TrimSpace(os.Getenv(driverEnv)) == "" {
		models, err := modelconfig.Load(agentDirPath, nil)
		if err != nil {
			return err
		}
		configDriver = models.Driver
	}
	driver, err := driverOption(resolveDriver(*driverName, os.Getenv, configDriver), resolveDriverCommand(*driverCommand, os.Getenv), *agyPath)
	if err != nil {
		return err
	}
	options := []core.Option{core.WithLogger(logger), driver}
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- rpc.Serve(ctx, os.Stdin, os.Stdout, c)
	}()
	select {
	case err = <-done:
	case <-ctx.Done():
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		select {
		case err = <-done:
		case <-timer.C:
		}
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer shutdownCancel()
	defer errs.Join(&err, func() error {
		return c.Close(shutdownCtx)
	})
	return err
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
