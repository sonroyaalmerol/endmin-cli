package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

type stringList []string

func (s *stringList) String() string {
	return strings.Join(*s, ",")
}

func (s *stringList) Set(value string) error {
	*s = append(*s, value)
	return nil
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

func main() {
	if err := run(os.Args[1:]); err != nil {
		if _, writeErr := fmt.Fprintln(os.Stderr, err); writeErr != nil {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 0 && args[0] == workflow.BridgeSubcommand {
		return runBridge(args[1:])
	}
	flags := flag.NewFlagSet("endmin-web", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	addr := flags.String("addr", "127.0.0.1:7878", "listen address")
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
		models, loadErr := modelconfig.Load(agentDirPath, nil)
		if loadErr != nil {
			return loadErr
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
	cwd, err := os.Getwd()
	if err != nil {
		cwd = ""
	}
	webServer := webui.New(c, webui.Options{
		Logger:            logger,
		AgentDir:          agentDirPath,
		DefaultModel:      *model,
		DefaultEffort:     *effort,
		DefaultCwd:        cwd,
		AddDirs:           append([]string(nil), addDirs...),
		PermissionTimeout: *permissionTimeout,
		CancelGrace:       *cancelGrace,
	})
	mux := http.NewServeMux()
	mux.Handle("/", webServer.Handler())
	httpServer := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	httpServer.RegisterOnShutdown(webServer.Shutdown)
	warnAddress(logger, *addr)
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		webServer.Close()
		return errors.Join(err, c.Close(context.Background()))
	}
	logger.Info("endmin-web listening", "addr", listener.Addr().String())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serveErr := make(chan error, 1)
	var serveWG sync.WaitGroup
	serveWG.Go(func() {
		serveErr <- httpServer.Serve(listener)
	})
	var runErr error
	select {
	case err = <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			runErr = err
		}
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	shutdownErr := httpServer.Shutdown(shutdownCtx)
	cancel()
	serveWG.Wait()
	coreCtx, coreCancel := context.WithTimeout(context.Background(), 5*time.Second)
	coreErr := c.Close(coreCtx)
	coreCancel()
	webServer.Close()
	return errors.Join(runErr, shutdownErr, coreErr)
}

func runBridge(args []string) error {
	flags := flag.NewFlagSet(workflow.BridgeSubcommand, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	socket := flags.String("socket", "", "bridge unix socket path")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *socket == "" {
		return errors.New("mcp-bridge: --socket is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return workflow.RunBridge(ctx, *socket, os.Getenv(workflow.BridgeTokenEnv), os.Stdin, os.Stdout)
}

func warnAddress(logger *slog.Logger, addr string) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		logger.Warn("cannot parse listen address", "addr", addr, "error", err)
		return
	}
	if host == "" {
		logger.Warn("listening on all interfaces", "addr", addr)
		return
	}
	if strings.EqualFold(host, "localhost") {
		return
	}
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil && ip.IsLoopback() {
		return
	}
	logger.Warn("listening on a non-loopback address", "addr", addr)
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
