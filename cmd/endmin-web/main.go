package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/accounts"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyoauth"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/netguard"
	"github.com/sonroyaalmerol/endmin-cli/internal/oidcauth"
	"github.com/sonroyaalmerol/endmin-cli/internal/saas"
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
	clientSecretEnv        = "ENDMIN_OIDC_CLIENT_SECRET"
	antigravityClientIDEnv = "ENDMIN_ANTIGRAVITY_CLIENT_ID"
	antigravitySecretEnv   = "ENDMIN_ANTIGRAVITY_CLIENT_SECRET"
	discoveryTimeout       = 15 * time.Second

	driverAgy = "agy"
	driverACP = "acp"
	driverAPI = "api"
)

var (
	errRestart = errors.New("restart requested")
	lookPath   = exec.LookPath
)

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

func companionOption(name, agyPath string, antigravityOff bool) core.Driver {
	available := true
	if name == driverAPI {
		_, err := lookPath(cmp.Or(strings.TrimSpace(agyPath), "agy"))
		available = err == nil
	}
	return core.CompanionFor(name, agyPath, antigravityOff, available)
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

type config struct {
	agentDir      string
	oidcIssuer    string
	oidcClientID  string
	oidcSecret    string
	externalURL   string
	scopes        []string
	usernameClaim string
	adminClaim    string
	adminValues   []string
	allowedClaim  string
	allowedValues []string
	clientAuth    string
	prompt        string
	maxAge        time.Duration
	acrValues     []string
	dataDir       string
	antigravity   string
	tenantDriver  string
	agyClientID   string
	agySecret     string
	providerAllow []string
	secureCookies bool
	sessionTTL    time.Duration
}

func parseFlags(args []string) (config, *flag.FlagSet, error) {
	var cfg config
	flags := flag.NewFlagSet("endmin-web", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.String("addr", "", "listen address (default: the settings db, then 127.0.0.1:7878)")
	flags.String("agy", "", "path to the agy binary (default: the settings db)")
	flags.String("driver", "", "primary driver: agy, acp or api (default: the settings db)")
	flags.String("driver-command", "", "command the acp driver runs (default: the settings db)")
	flags.StringVar(&cfg.agentDir, "agent-dir", "", "agent state directory")
	flags.String("model", "", "default model (default: the settings db)")
	flags.String("effort", "", "default effort level (default: the settings db)")
	flags.Duration("permission-timeout", 0, "permission response timeout (default: the settings db)")
	flags.Duration("cancel-grace", 0, "cancel grace period (default: the settings db)")
	flags.Bool("fs", false, "advertise ACP file system capabilities (default: the settings db)")
	flags.String("log-level", "", "log level: debug, info, warn or error (default: the settings db)")
	flags.Var(&stringList{}, "add-dir", "additional working directory, repeatable (default: the settings db)")
	flags.StringVar(&cfg.oidcIssuer, "oidc-issuer", "", "OpenID Connect issuer URL; enables multi-user mode")
	flags.StringVar(&cfg.oidcClientID, "oidc-client-id", "", "OpenID Connect client identifier")
	flags.String("oidc-client-secret-file", "", "file with the OpenID Connect client secret (or ENDMIN_OIDC_CLIENT_SECRET)")
	flags.String("antigravity-client-id", "", "Google OAuth client identifier for Antigravity sign-in (or ENDMIN_ANTIGRAVITY_CLIENT_ID)")
	flags.String("antigravity-client-secret-file", "", "file with the Antigravity Google client secret (or ENDMIN_ANTIGRAVITY_CLIENT_SECRET)")
	flags.StringVar(&cfg.externalURL, "external-url", "", "public base URL of this service")
	var scopes, adminValues, allowedValues, acrValues stringList
	flags.Var(&scopes, "oidc-scopes", "OpenID Connect scope, repeatable")
	flags.StringVar(&cfg.usernameClaim, "oidc-username-claim", "", "claim used for the username (default preferred_username)")
	flags.StringVar(&cfg.adminClaim, "oidc-admin-claim", "", "claim that grants administrator access")
	flags.Var(&adminValues, "oidc-admin-values", "value of the admin claim that grants access, repeatable")
	flags.StringVar(&cfg.allowedClaim, "oidc-allowed-claim", "", "claim that gates login")
	flags.Var(&allowedValues, "oidc-allowed-values", "allowed value of the gating claim, repeatable")
	flags.StringVar(&cfg.clientAuth, "oidc-client-auth", "", "token endpoint client authentication: client_secret_basic or client_secret_post")
	flags.StringVar(&cfg.prompt, "oidc-prompt", "", "authorization prompt parameter")
	flags.DurationVar(&cfg.maxAge, "oidc-max-age", 0, "maximum authentication age")
	flags.Var(&acrValues, "oidc-acr-values", "requested authentication context class, repeatable")
	flags.StringVar(&cfg.dataDir, "data-dir", "", "tenant data directory (default: <agent-dir>/tenants)")
	flags.StringVar(&cfg.antigravity, "antigravity", "own", "antigravity mode per tenant: own, shared (admins only) or off")
	flags.StringVar(&cfg.tenantDriver, "tenant-driver", "agy", "default tenant driver: agy or api")
	var providerAllow stringList
	flags.Var(&providerAllow, "provider-allow-cidr", "CIDR or IP tenants may use as a provider base URL target, repeatable (or ENDMIN_PROVIDER_ALLOW_CIDR, comma-separated)")
	flags.Bool("secure-cookies", false, "mark cookies Secure (default: true when the external URL is https)")
	flags.DurationVar(&cfg.sessionTTL, "session-ttl", 168*time.Hour, "local session lifetime")
	if err := flags.Parse(args); err != nil {
		return cfg, flags, err
	}
	cfg.scopes = scopes
	cfg.adminValues = adminValues
	cfg.allowedValues = allowedValues
	cfg.acrValues = acrValues
	cfg.providerAllow = append(cfg.providerAllow, providerAllow...)
	for _, value := range strings.Split(os.Getenv("ENDMIN_PROVIDER_ALLOW_CIDR"), ",") {
		if value = strings.TrimSpace(value); value != "" {
			cfg.providerAllow = append(cfg.providerAllow, value)
		}
	}
	cfg.dataDir = strings.TrimSpace(cfg.dataDir)
	secureSet := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "secure-cookies" {
			secureSet = true
		}
	})
	secure := flags.Lookup("secure-cookies").Value.String() == "true"
	if !secureSet {
		secure = strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.externalURL)), "https://")
	}
	cfg.secureCookies = secure
	secretFile := flags.Lookup("oidc-client-secret-file").Value.String()
	secret, err := readClientSecret(secretFile)
	if err != nil {
		return cfg, flags, err
	}
	cfg.oidcSecret = secret
	cfg.agyClientID = strings.TrimSpace(flags.Lookup("antigravity-client-id").Value.String())
	if cfg.agyClientID == "" {
		cfg.agyClientID = strings.TrimSpace(os.Getenv(antigravityClientIDEnv))
	}
	if cfg.agyClientID == "" {
		cfg.agyClientID = agyoauth.ConsumerClientID
	}
	agySecret, err := readSecret(flags.Lookup("antigravity-client-secret-file").Value.String(), antigravitySecretEnv)
	if err != nil {
		return cfg, flags, err
	}
	cfg.agySecret = agySecret
	if err := validateConfig(cfg); err != nil {
		return cfg, flags, err
	}
	return cfg, flags, nil
}

func readClientSecret(path string) (string, error) {
	return readSecret(path, clientSecretEnv)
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

func validateConfig(cfg config) error {
	if cfg.oidcIssuer == "" {
		return nil
	}
	if strings.TrimSpace(cfg.oidcClientID) == "" {
		return errors.New("--oidc-client-id is required with --oidc-issuer")
	}
	if strings.TrimSpace(cfg.externalURL) == "" {
		return errors.New("--external-url is required with --oidc-issuer")
	}
	parsed, err := url.Parse(cfg.externalURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("--external-url %q is not an absolute URL", cfg.externalURL)
	}
	if cfg.sessionTTL <= 0 {
		return errors.New("--session-ttl must be positive")
	}
	if _, err := saas.ParseAntigravity(cfg.antigravity); err != nil {
		return err
	}
	if _, err := saas.ParseDriver(cfg.tenantDriver); err != nil {
		return err
	}
	if _, err := parseAllow(cfg.providerAllow); err != nil {
		return err
	}
	return nil
}

func parseAllow(values []string) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		prefix, err := netguard.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("--provider-allow-cidr %q: %w", value, err)
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes, nil
}

func run(args []string) (err error) {
	if len(args) > 0 && args[0] == workflow.BridgeSubcommand {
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
	if cfg.oidcIssuer != "" {
		return runMultiUser(cfg, agentDirPath, store, logger)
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
	companion := companionOption(driverName, agyPath, false)
	if companion != nil {
		options = append(options, core.WithCompanionDriver(companion))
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
	var agyModels interface {
		Models(context.Context) ([]ports.Model, error)
	}
	if companion != nil || driverName != driverAPI {
		agyModels = c.AgyCatalog()
	}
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
		ProviderModels:    inventory.NewProviderLister(),
		AgyModels:         agyModels,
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

func runMultiUser(cfg config, agentDir string, store *settings.Store, logger *slog.Logger) (err error) {
	mode, err := saas.ParseAntigravity(cfg.antigravity)
	if err != nil {
		return err
	}
	driver, err := saas.ParseDriver(cfg.tenantDriver)
	if err != nil {
		return err
	}
	if mode == saas.AntigravityOff {
		driver = saas.DriverAPI
	}
	agyPath, err := store.String("agy.path")
	if err != nil {
		return err
	}
	var agyOAuth *agyoauth.Source
	if mode == saas.AntigravityOwn || mode == saas.AntigravityShared {
		agyOAuth = agyoauth.NewSource(cfg.agyClientID, cfg.agySecret, agyPath)
		logger.Info("antigravity google sign-in", "client_secret", cfg.agySecret != "")
	}
	maxRuns, err := store.Int("web.max_runs")
	if err != nil {
		return err
	}
	fileSystem, err := store.Bool("fs.advertise")
	if err != nil {
		return err
	}
	dataDir := cfg.dataDir
	if dataDir == "" {
		dataDir = filepath.Join(agentDir, "tenants")
	}
	allow, err := parseAllow(cfg.providerAllow)
	if err != nil {
		return err
	}
	logger.Info("tenant provider egress guard enabled", "allow", len(allow))
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("create the data directory: %w", err)
	}
	accountStore, err := accounts.Open(filepath.Join(dataDir, "accounts.db"))
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, accountStore.Close())
	}()
	managerCtx, cancelManager := context.WithCancel(context.Background())
	manager, err := saas.Open(managerCtx, saas.Options{
		DataDir:          dataDir,
		Accounts:         accountStore,
		Logger:           logger,
		AntigravityMode:  mode,
		DefaultDriver:    driver,
		AgyPath:          agyPath,
		AntigravityOAuth: agyOAuth,
		MaxRuns:          maxRuns,
		FileSystem:       fileSystem,
		Egress:           &netguard.Policy{Allow: allow},
	})
	if err != nil {
		cancelManager()
		return err
	}
	defer func() {
		err = errors.Join(err, manager.Close())
		cancelManager()
	}()
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.externalURL), "/")
	discoveryCtx, cancelDiscovery := context.WithTimeout(context.Background(), discoveryTimeout)
	auth, err := oidcauth.New(discoveryCtx, oidcauth.Options{
		Config: oidcauth.Config{
			Issuer:                cfg.oidcIssuer,
			ClientID:              cfg.oidcClientID,
			ClientSecret:          cfg.oidcSecret,
			RedirectURL:           baseURL + "/auth/callback",
			Scopes:                cfg.scopes,
			ClientAuth:            cfg.clientAuth,
			UsernameClaim:         cfg.usernameClaim,
			AdminClaim:            cfg.adminClaim,
			AdminValues:           cfg.adminValues,
			AllowedClaim:          cfg.allowedClaim,
			AllowedValues:         cfg.allowedValues,
			Prompt:                cfg.prompt,
			MaxAge:                cfg.maxAge,
			ACRValues:             cfg.acrValues,
			PostLogoutRedirectURL: baseURL + "/signed-out",
			ProviderName:          cfg.oidcClientID,
			SessionTTL:            cfg.sessionTTL,
			SecureCookies:         cfg.secureCookies,
			CookieKeyPath:         filepath.Join(dataDir, "oidc-cookie.key"),
		},
		Store:        accountStore,
		Logger:       logger,
		OnSessionEnd: manager.Evict,
	})
	cancelDiscovery()
	if err != nil {
		return err
	}
	front := saas.NewFront(saas.FrontOptions{
		Accounts:   accountStore,
		Auth:       auth,
		Manager:    manager,
		Logger:     logger,
		ClaimAdmin: cfg.adminClaim != "",
	})
	mux := http.NewServeMux()
	mux.Handle("/", front.Handler())
	httpServer := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	httpServer.RegisterOnShutdown(manager.Shutdown)
	listenAddr, err := store.String("web.addr")
	if err != nil {
		return err
	}
	warnAddress(logger, listenAddr)
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return err
	}
	logger.Info("endmin-web multi-user listening", "addr", listener.Addr().String(), "issuer", cfg.oidcIssuer)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serveErr := make(chan error, 1)
	var serveWG sync.WaitGroup
	serveWG.Go(func() {
		serveErr <- httpServer.Serve(listener)
	})
	select {
	case serveErrValue := <-serveErr:
		if serveErrValue != nil && !errors.Is(serveErrValue, http.ErrServerClosed) {
			err = serveErrValue
		}
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err = errors.Join(err, httpServer.Shutdown(shutdownCtx))
	cancel()
	serveWG.Wait()
	return err
}
