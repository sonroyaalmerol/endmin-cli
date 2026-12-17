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
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui"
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
	antigravityClientIDEnv = "ENDMIN_ANTIGRAVITY_CLIENT_ID"
	antigravitySecretEnv   = "ENDMIN_ANTIGRAVITY_CLIENT_SECRET"
	discoveryTimeout       = 15 * time.Second
)

var errRestart = errors.New("restart requested")

func main() {
	// Without it, even git status writes to the index of the project.
	if err := os.Setenv("GIT_OPTIONAL_LOCKS", "0"); err != nil {
		os.Exit(1)
	}
	if err := runWithRestart(os.Args[1:]); err != nil {
		if _, writeErr := fmt.Fprintln(os.Stderr, err); writeErr != nil {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

// isRestart reports whether err asks main to restart the server.
func isRestart(err error) bool {
	return errors.Is(err, errRestart)
}

type config struct {
	agentDir    string
	model       string
	agyClientID string
	agySecret   string
}

func parseFlags(args []string) (config, *flag.FlagSet, error) {
	var cfg config
	flags := flag.NewFlagSet("endmin-web", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.String("addr", "", "listen address (default: the settings db, then 127.0.0.1:7878)")
	flags.String("agy", "", "path to the agy binary (default: the settings db)")
	flags.StringVar(&cfg.agentDir, "agent-dir", "", "agent state directory")
	flags.StringVar(&cfg.model, "model", "", "default model (default: the settings db)")
	flags.String("effort", "", "default effort level (default: the settings db)")
	flags.Duration("permission-timeout", 0, "permission response timeout (default: the settings db)")
	flags.Duration("cancel-grace", 0, "cancel grace period (default: the settings db)")
	flags.Bool("fs", false, "advertise ACP file system capabilities (default: the settings db)")
	flags.String("log-level", "", "log level: debug, info, warn or error (default: the settings db)")
	flags.Var(&stringList{}, "add-dir", "additional working directory, repeatable (default: the settings db)")
	flags.String("antigravity-client-id", "", "Google OAuth client identifier for Antigravity sign-in (or ENDMIN_ANTIGRAVITY_CLIENT_ID)")
	flags.String("antigravity-client-secret-file", "", "file with the Antigravity Google client secret (or ENDMIN_ANTIGRAVITY_CLIENT_SECRET)")
	if err := flags.Parse(args); err != nil {
		return cfg, flags, err
	}
	cfg.agyClientID = strings.TrimSpace(flags.Lookup("antigravity-client-id").Value.String())
	if cfg.agyClientID == "" {
		cfg.agyClientID = strings.TrimSpace(os.Getenv(antigravityClientIDEnv))
	}
	if cfg.agyClientID == "" {
		cfg.agyClientID = settings.AgyConsumerClientID
	}
	agySecret, err := readSecret(flags.Lookup("antigravity-client-secret-file").Value.String(), antigravitySecretEnv)
	if err != nil {
		return cfg, flags, err
	}
	cfg.agySecret = agySecret
	return cfg, flags, nil
}

func readSecret(path, env string) (string, error) {
	if strings.TrimSpace(path) != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read the client secret: %w", err)
		}
		return strings.TrimSpace(string(data)), nil
	}
	return strings.TrimSpace(os.Getenv(env)), nil
}

func run(args []string) (err error) {
	if len(args) > 0 && args[0] == core.BridgeSubcommand {
		return runBridge(args[1:])
	}
	cfg, flags, err := parseFlags(args)
	if err != nil {
		return err
	}
	agentDirPath := cfg.agentDir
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
	// The signal context is installed before the agy lifecycle runs, so a signal
	// cancels an in-flight download, installer or update subprocess before the
	// server starts listening.
	ctx, stop := signal.NotifyContext(context.Background(), serverSignals()...)
	defer stop()
	agyPath, err := settings.EnsureAgy(ctx, agentDirPath, store, logger)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	fileSystem, err := store.Bool("fs.advertise")
	if err != nil {
		return err
	}
	options := []core.Option{
		core.WithLogger(logger),
		core.WithSettings(store),
		core.WithAgentDir(agentDirPath),
		core.WithAgyPath(agyPath),
	}
	if cfg.model != "" {
		options = append(options, core.WithModel(cfg.model))
	}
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
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	modelCfg, err := store.ModelConfig()
	if err != nil {
		return err
	}
	defaultModel := ""
	if primary := modelCfg.Chain(spec.Primary); len(primary) > 0 {
		defaultModel = primary[0]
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
		ProviderModels:    llm.NewProviderLister(),
		AgyModels:         c.AgyCatalog(),
		AntigravityOAuth:  settings.NewAgySource(cfg.agyClientID, cfg.agySecret, agyPath),
		Home:              home,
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
	flags := flag.NewFlagSet(core.BridgeSubcommand, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	socket := flags.String("socket", "", "bridge unix socket path")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *socket == "" {
		return errors.New("mcp-bridge: --socket is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), bridgeSignals()...)
	defer stop()
	return core.RunBridge(ctx, *socket, os.Getenv(core.BridgeTokenEnv), os.Stdin, os.Stdout)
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
