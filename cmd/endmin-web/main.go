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
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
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
)

var errRestart = errors.New("restart requested")

func resolveDriver(store *settings.Store) (string, error) {
	entry, err := store.Get("driver")
	if err != nil {
		return "", err
	}
	if entry.Source != settings.SourceDefault {
		return entry.Value, nil
	}
	models, err := store.ModelConfig()
	if err != nil {
		return "", err
	}
	if value := strings.TrimSpace(models.Driver); value != "" {
		return value, nil
	}
	return entry.Value, nil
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
	err := run(os.Args[1:])
	if errors.Is(err, errRestart) {
		reExec()
		return
	}
	if err != nil {
		if _, writeErr := fmt.Fprintln(os.Stderr, err); writeErr != nil {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func reExec() {
	exe, err := os.Executable()
	if err != nil {
		if _, writeErr := fmt.Fprintln(os.Stderr, err); writeErr != nil {
			os.Exit(2)
		}
		os.Exit(1)
	}
	if err := syscall.Exec(exe, os.Args, os.Environ()); err != nil {
		if _, writeErr := fmt.Fprintln(os.Stderr, err); writeErr != nil {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func run(args []string) (err error) {
	if len(args) > 0 && args[0] == workflow.BridgeSubcommand {
		return runBridge(args[1:])
	}
	flags := flag.NewFlagSet("endmin-web", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.String("addr", "", "listen address (default: the settings db, then 127.0.0.1:7878)")
	flags.String("agy", "", "path to the agy binary (default: the settings db)")
	flags.String("driver", "", "primary driver: agy, acp or api (default: the settings db)")
	flags.String("driver-command", "", "command the acp driver runs (default: the settings db)")
	agentDir := flags.String("agent-dir", "", "agent state directory")
	flags.String("model", "", "default model (default: the settings db)")
	flags.String("effort", "", "default effort level (default: the settings db)")
	flags.Duration("permission-timeout", 0, "permission response timeout (default: the settings db)")
	flags.Duration("cancel-grace", 0, "cancel grace period (default: the settings db)")
	flags.Bool("fs", false, "advertise ACP file system capabilities (default: the settings db)")
	flags.String("log-level", "", "log level: debug, info, warn or error (default: the settings db)")
	flags.Var(&stringList{}, "add-dir", "additional working directory, repeatable (default: the settings db)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	agentDirPath := strings.TrimSpace(*agentDir)
	if agentDirPath == "" {
		agentDirPath, err = core.DefaultAgentDir()
		if err != nil {
			return err
		}
	}
	store, err := openSettings(agentDirPath, flags)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, store.Close())
	}()
	logLevel, err := store.String("log.level")
	if err != nil {
		return err
	}
	logger, err := newLogger(logLevel)
	if err != nil {
		return err
	}
	driverName, err := resolveDriver(store)
	if err != nil {
		return err
	}
	driverCommand, err := store.String("driver.command")
	if err != nil {
		return err
	}
	agyPath, err := store.String("agy.path")
	if err != nil {
		return err
	}
	driver, err := driverOption(driverName, driverCommand, agyPath)
	if err != nil {
		return err
	}
	fileSystem, err := store.Bool("fs.advertise")
	if err != nil {
		return err
	}
	options := []core.Option{core.WithLogger(logger), core.WithSettings(store), core.WithAgentDir(agentDirPath), driver}
	if fileSystem {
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
	defaultModel, err := store.String("default.model")
	if err != nil {
		return err
	}
	defaultEffort, err := store.String("default.effort")
	if err != nil {
		return err
	}
	addDirs, err := store.List("add_dirs")
	if err != nil {
		return err
	}
	permissionTimeout, err := store.Duration("permission.timeout")
	if err != nil {
		return err
	}
	cancelGrace, err := store.Duration("cancel.grace")
	if err != nil {
		return err
	}
	maxRuns, err := store.Int("web.max_runs")
	if err != nil {
		return err
	}
	restartCh := make(chan struct{}, 1)
	webServer := webui.New(c, webui.Options{
		Logger:            logger,
		AgentDir:          agentDirPath,
		DefaultModel:      defaultModel,
		DefaultEffort:     defaultEffort,
		DefaultCwd:        cwd,
		AddDirs:           append([]string(nil), addDirs...),
		PermissionTimeout: permissionTimeout,
		CancelGrace:       cancelGrace,
		MaxRuns:           maxRuns,
		Settings:          store,
		Restart: func() error {
			select {
			case restartCh <- struct{}{}:
			default:
			}
			return nil
		},
	})
	mux := http.NewServeMux()
	mux.Handle("/", webServer.Handler())
	httpServer := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	httpServer.RegisterOnShutdown(webServer.Shutdown)
	listenAddr, err := store.String("web.addr")
	if err != nil {
		return err
	}
	warnAddress(logger, listenAddr)
	listener, err := net.Listen("tcp", listenAddr)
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
	restarted := false
	select {
	case err = <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			runErr = err
		}
	case <-ctx.Done():
	case <-restartCh:
		restarted = true
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	shutdownErr := httpServer.Shutdown(shutdownCtx)
	cancel()
	serveWG.Wait()
	coreCtx, coreCancel := context.WithTimeout(context.Background(), 5*time.Second)
	coreErr := c.Close(coreCtx)
	coreCancel()
	webServer.Close()
	joined := errors.Join(runErr, shutdownErr, coreErr)
	if restarted && joined == nil {
		return errRestart
	}
	return joined
}

func openSettings(agentDir string, flags *flag.FlagSet) (*settings.Store, error) {
	base, err := settings.Open(agentDir)
	if err != nil {
		return nil, err
	}
	migrationLogger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if _, err := base.MigrateLegacy(context.Background(), settings.Legacy{AgentDir: agentDir, Env: os.Getenv, Logger: migrationLogger}, false); err != nil {
		return nil, errors.Join(err, base.Close())
	}
	store, err := base.WithOverlay(settings.Overlay(flags, settings.StartupMapping()))
	if err != nil {
		return nil, errors.Join(err, base.Close())
	}
	return store, nil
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
