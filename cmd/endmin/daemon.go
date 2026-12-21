package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/auth/github"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/scratch"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/skillsource"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelsdev"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings/agy"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/sessions"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/cli"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/rpc"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/service"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/setup"
	setupsteps "github.com/sonroyaalmerol/endmin-cli/internal/ui/setup/steps"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/web"
)

// errRestart asks the daemon to start again, as the web config page does to
// apply settings read only at start.
var errRestart = errors.New("restart requested")

func socketPath(agentDir string) string {
	return filepath.Join(agentDir, "daemon.sock")
}

func runDaemon(args []string) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "run":
			return serveDaemon(args[1:])
		case "install", "uninstall":
			return manageService(args[0], args[1:])
		case "status":
			return daemonStatus(args[1:], os.Stdout)
		case "stop":
			return stopDaemon(args[1:])
		}
		return fmt.Errorf("unknown daemon command %q: use run, install, uninstall, status or stop", args[0])
	}
	return serveDaemon(args)
}

// serveDaemon serves until a signal or a frontend stops it, starting again
// in place when the web config page asks for a restart.
func serveDaemon(args []string) (err error) {
	// Service managers often omit the directory where go install puts
	// task and other build tools. Keep the existing PATH in front.
	if home, err := os.UserHomeDir(); err == nil {
		path := os.Getenv("PATH")
		if updated := withGoBin(path, home); updated != path {
			if err := os.Setenv("PATH", updated); err != nil {
				return err
			}
		}
	}
	temp, tempErr := scratch.TakeTemp()
	if tempErr != nil {
		// The system's temporary directory serves as well, without the cleaning.
		slog.Warn("daemon: take a temporary directory", "error", tempErr)
	}
	defer base.JoinErr(&err, temp.Close)
	for {
		err := serveOnce(args, temp)
		if !errors.Is(err, errRestart) {
			return err
		}
	}
}

func withGoBin(path, home string) string {
	bin := filepath.Join(home, "go", "bin")
	if !filepath.IsAbs(bin) || strings.ContainsRune(bin, os.PathListSeparator) || slices.Contains(filepath.SplitList(path), bin) {
		return path
	}
	if info, err := os.Stat(bin); err != nil || !info.IsDir() {
		return path
	}
	if path == "" {
		return bin
	}
	return path + string(os.PathListSeparator) + bin
}

func daemonFlags() (*flag.FlagSet, *daemonConfig) {
	cfg := &daemonConfig{}
	flags := flag.NewFlagSet("endmin daemon", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.StringVar(&cfg.agentDir, "agent-dir", "", "agent state directory")
	flags.StringVar(&cfg.model, "model", "", "default model as <provider>/<id> (default: the settings db)")
	flags.StringVar(&cfg.acpCommand, "acp-command", "", "register an ephemeral acp provider that runs this command")
	flags.Var(&cfg.acpArgs, "acp-arg", "argument for --acp-command, repeatable")
	flags.String("addr", "", "web UI listen address (default: the settings db, then 127.0.0.1:7878)")
	flags.String("agy", "", "path to the agy binary (default: the settings db)")
	flags.String("effort", "", "default effort level (default: the settings db)")
	flags.Duration("permission-timeout", 0, "permission response timeout (default: the settings db)")
	flags.Duration("cancel-grace", 0, "cancel grace period (default: the settings db)")
	flags.Bool("fs", false, "advertise ACP file system capabilities (default: the settings db)")
	flags.String("log-level", "", "log level: debug, info, warn or error (default: the settings db)")
	flags.Var(&cli.Strings{}, "add-dir", "additional working directory, repeatable (default: the settings db)")
	flags.BoolVar(&cfg.noWeb, "no-web", false, "serve no web UI")
	return flags, cfg
}

type daemonConfig struct {
	agentDir   string
	model      string
	acpCommand string
	acpArgs    cli.Strings
	noWeb      bool
}

func serveOnce(args []string, temp *scratch.Dir) (err error) {
	flags, cfg := daemonFlags()
	if err := flags.Parse(args); err != nil {
		return err
	}
	agentDir, err := cli.AgentDir(cfg.agentDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return err
	}
	unlock, err := fileio.TryLock(filepath.Join(agentDir, "daemon.lock"))
	if errors.Is(err, fileio.ErrLocked) {
		return fmt.Errorf("a daemon already runs for %s", agentDir)
	}
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, unlock)
	store, err := openSettings(agentDir, flags, os.Stderr)
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, store.Close)
	logLevel, err := store.String("log.level")
	if err != nil {
		return err
	}
	logger, level, err := newLevelLogger(logLevel, os.Stderr)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), process.ShutdownSignals()...)
	defer stop()
	agyPath, err := store.String("agy.path")
	if err != nil {
		return err
	}
	acpTarget := strings.TrimSpace(cfg.acpCommand)
	if acpTarget == "" {
		agyPath = agy.Find(agyPath)
	}
	serveCtx, cancel := context.WithCancel(ctx)
	var profiles sync.WaitGroup
	profiles.Add(1)
	go func() {
		defer profiles.Done()
		servePprof(serveCtx, logger)
	}()
	defer func() {
		cancel()
		profiles.Wait()
	}()
	place := &tailnetPlace{ctx: serveCtx, store: store, agentDir: agentDir, log: logger}
	defer base.JoinErr(&err, func() error {
		cancel()
		return place.Close()
	})
	if err := place.begin(); err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	agySource := agy.NewSource(agyClientID(), strings.TrimSpace(os.Getenv("ENDMIN_ANTIGRAVITY_CLIENT_SECRET")), agyPath)
	var moved func()
	gh := &github.GitHub{Store: store}
	skillKeeper := newSkillKeeper(agentDir, store, gh)
	config := settings.NewConfigService(store, agentDir, home, agySource)
	steps := setupsteps.Deps{Config: config, GitHub: gh, Tailnet: place}
	if svc := (service.Daemon{AgentDir: agentDir}); svc.Possible() {
		steps.Startup, steps.Install = svc.Installed, svc.Enable
	}
	tasks := setupsteps.All(steps)
	if acpTarget != "" {
		// The agent that was named brings its own models.
		tasks = slices.DeleteFunc(tasks, func(task setup.Task) bool {
			return task.ID == setupsteps.Models || task.ID == setupsteps.Lead
		})
	}
	ready := make(chan struct{})
	engine := setup.New(serveCtx, agentDir, tasks, func() {
		select {
		case <-ready:
			moved()
		default:
		}
	}, logger)
	defer base.JoinErr(&err, func() error {
		cancel()
		return engine.Close()
	})
	credentials := &setupsteps.Credentials{Engine: engine, GitHub: gh, Store: store}
	if err := signInGit(serveCtx, agentDir, credentials); err != nil {
		return err
	}
	var c *core.Core
	viewers := preview.NewViewers()
	previews := preview.New(serveCtx, preview.Options{
		Node:    place,
		Viewers: viewers,
		Logger:  logger,
		Announce: func(runID, target string, link preview.Link) {
			if run, err := c.Run(runID); err == nil {
				run.Notify("info", "From here, "+target+" opens at "+link.URL)
			}
		},
	})
	defer base.JoinErr(&err, previews.Close)
	options := []core.Option{
		core.WithPreviews(previews),
		core.WithGitHub(credentials),
		core.WithSkillSources(skillKeeper),
		core.WithLogger(logger),
		core.WithSettings(store),
		core.WithAgentDir(agentDir),
		core.WithAgyPath(agyPath),
		core.WithRunStore(),
		core.WithPricing(modelsdev.Live{}),
		core.WithTidyTemp(temp.Tidy),
	}
	modelsdev.Use(filepath.Join(agentDir, "models-dev.json"))
	model := spec.NormalizeModelKey(cfg.model)
	if acpTarget != "" {
		option, err := acpOption(acpTarget, cfg.acpArgs)
		if err != nil {
			return err
		}
		options = append(options, option)
		if model == "" {
			model = defaultModelKey()
		}
	}
	if model != "" {
		options = append(options, core.WithModel(model))
	}
	c, err = core.New(options...)
	if err != nil {
		return err
	}
	shutdown := func() error {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return c.Close(closeCtx)
	}
	defer base.JoinErr(&err, shutdown)

	var restarted atomic.Bool
	ask := func() {
		restarted.Store(true)
		cancel()
	}
	var screens *app.Screens
	var ui *webServer
	ctrl := &daemonControl{
		version:   version,
		agentDir:  agentDir,
		socket:    socketPath(agentDir),
		logPath:   filepath.Join(agentDir, "daemon.log"),
		startedAt: time.Now(),
		runs:      func() int { return len(c.Runs()) },
		screens:   func() int { return screens.Count() },
		webURL:    func() string { return ui.url() },
		tailnet:   place.place,
		service:   func() string { return daemonServiceState(agentDir) },
		restart:   ask,
		stop:      cancel,
	}
	screens = app.NewScreens(serveCtx, app.Options{
		Backend: app.CoreBackend(c), Config: config, Sessions: &sessions.Store{Dir: filepath.Join(agentDir, "sessions")},
		Metrics: app.CoreMetrics(c), Setup: engine, AgentDir: agentDir, Home: home, Version: version, Model: model,
		Daemon: ctrl,
	}, viewers)
	defer screens.Close()
	server := daemon.New(daemon.Options{
		Core:     c,
		Settings: store,
		Screens:  screens,
		RPC:      rpc.Options{Settings: store},
		AgentDir: agentDir,
		Home:     home,
		Logger:   logger,
		Stop:     cancel,
		Build:    version,
		Tailnet:  place.place,
		Web:      func() string { return ui.url() },
		Git:      credentials,
	})
	moved = func() { screens.Tell(app.Moved{}) }
	close(ready)
	sock := socketPath(agentDir)
	if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", sock, err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		return errors.Join(err, ln.Close())
	}
	logger.Info("endmin daemon listening", "socket", sock)
	var wg sync.WaitGroup
	serveErr := make(chan error, 2)
	wg.Go(func() { serveErr <- server.Serve(serveCtx, ln, true) })
	wg.Go(func() { keepModelsFresh(serveCtx, logger) })
	// The runs going on when the daemon stopped last start again, while
	// frontends can already attach.
	wg.Go(func() {
		restored, err := c.RestoreLive(serveCtx)
		if err != nil {
			logger.Warn("restore the runs that were going on", "error", err)
		}
		if len(restored) > 0 {
			logger.Info("restored the runs that were going on", "runs", len(restored))
		}
	})
	var quiet atomic.Bool
	// restartQuietly starts again in place, which the runs outlast, once no
	// run is working, so a setting only a new start can take applies by
	// itself without cutting a turn short.
	restartQuietly := func(why string) {
		if !quiet.CompareAndSwap(false, true) {
			return
		}
		wg.Go(func() {
			for serveCtx.Err() == nil {
				if !c.Busy() {
					logger.Info("starting again in place", "why", why)
					ask()
					return
				}
				select {
				case <-serveCtx.Done():
				case <-time.After(quietPoll):
				}
			}
		})
	}
	agyNudge := make(chan struct{}, 1)
	config.AgySignedIn = func() {
		select {
		case agyNudge <- struct{}{}:
		default:
		}
	}
	skillsNudge := make(chan struct{}, 1)
	wg.Go(func() { skillKeeper.Keep(serveCtx, skillsNudge, logger) })
	if acpTarget == "" {
		// agy updates while frontends are in already, now and then and
		// whenever its settings change or a sign-in installed it. Another agy
		// than the one in use is picked up by starting again in place.
		wg.Go(func() {
			keepAgy(serveCtx, agentDir, store, logger, agyNudge, func(path string) {
				if path != agyPath {
					restartQuietly("agy is now at " + path)
				}
			})
		})
	}
	if !cfg.noWeb {
		ui, err = startWeb(store, screens, logger)
		if err != nil {
			cancel()
			wg.Wait()
			return err
		}
		wg.Go(func() { serveErr <- ui.run(serveCtx) })
	}
	place.serve(server, ui)
	wg.Go(func() {
		settings.Watch(serveCtx, store, settings.WatchInterval, logger, func(keys []string) {
			applySettings(keys, settingsTargets{
				store: store, logger: logger, level: level, tailnet: place, web: ui, agy: agyNudge, skills: skillsNudge,
			})
		})
	})
	select {
	case err = <-serveErr:
		cancel()
	case <-serveCtx.Done():
	}
	wg.Wait()
	server.Wait()
	if removeErr := os.Remove(sock); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		logger.Warn("remove the socket", "socket", sock, "error", removeErr)
	}
	if restarted.Load() && err == nil {
		return errRestart
	}
	return err
}

// quietPoll is how often a restart in place looks whether the runs are idle.
const quietPoll = 5 * time.Second

// agyCheck is how often agy is looked after when nothing asks sooner.
const agyCheck = time.Hour

// keepAgy updates agy as its settings say, now, every agyCheck and on every
// nudge, and hands use where agy is then.
func keepAgy(ctx context.Context, agentDir string, store *settings.Store, logger *slog.Logger, nudge <-chan struct{}, use func(path string)) {
	for {
		ensured, err := settings.UpdateAgy(ctx, agentDir, store, logger)
		if err != nil {
			logger.Warn("update agy", "error", err)
		} else if ctx.Err() == nil {
			set, err := store.String("agy.path")
			if err != nil {
				logger.Warn("read agy.path", "error", err)
			} else if path := cmp.Or(agy.Find(set), ensured); path != "" {
				use(path)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-nudge:
		case <-time.After(agyCheck):
		}
	}
}

// settingsTargets are the parts of a running daemon that hold settings they
// read when they started, and take a change to them in place.
type settingsTargets struct {
	store   *settings.Store
	logger  *slog.Logger
	level   *slog.LevelVar
	tailnet *tailnetPlace
	web     *webServer
	agy     chan<- struct{}
	skills  chan<- struct{}
}

// applySettings hands each changed setting to the part that holds it. The
// other settings are read where they are used, so they need nothing here.
func applySettings(keys []string, t settingsTargets) {
	rejoin, agy, skills := false, false, false
	for _, key := range keys {
		switch {
		case key == "log.level":
			value, err := t.store.String(key)
			if err != nil {
				t.logger.Warn("read log.level", "error", err)
				continue
			}
			level, err := parseLogLevel(value)
			if err != nil {
				t.logger.Warn("log.level", "error", err)
				continue
			}
			t.level.Set(level)
		case strings.HasPrefix(key, "tailscale."):
			rejoin = true
		case key == "web.addr":
			addr, err := t.store.String(key)
			if err != nil {
				t.logger.Warn("read web.addr", "error", err)
				continue
			}
			if err := t.web.Rebind(addr); err != nil {
				t.logger.Warn("move the web UI", "addr", addr, "error", err)
			}
		case strings.HasPrefix(key, "agy."):
			agy = true
		case key == skillsource.Setting:
			skills = true
		}
	}
	if skills && t.skills != nil {
		select {
		case t.skills <- struct{}{}:
		default:
		}
	}
	if rejoin && t.tailnet != nil {
		t.tailnet.Reconcile()
	}
	if agy && t.agy != nil {
		select {
		case t.agy <- struct{}{}:
		default:
		}
	}
}

// keepModelsFresh fetches what models.dev knows about models once a day.
// Without it the snapshot built in stands, so a failure is only logged.
func keepModelsFresh(ctx context.Context, logger *slog.Logger) {
	client := &http.Client{Timeout: time.Minute}
	for {
		if err := modelsdev.Refresh(ctx, client); err != nil && ctx.Err() == nil {
			logger.Debug("refresh the models.dev catalog", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(6 * time.Hour):
		}
	}
}

func agyClientID() string {
	if id := strings.TrimSpace(os.Getenv("ENDMIN_ANTIGRAVITY_CLIENT_ID")); id != "" {
		return id
	}
	return agy.ConsumerClientID
}

// startWeb makes the web UI and listens for it on this machine.
func startWeb(store *settings.Store, screens *app.Screens, logger *slog.Logger) (*webServer, error) {
	addr, err := store.String("web.addr")
	if err != nil {
		return nil, err
	}
	handler, err := web.New(web.Options{Screens: screens, Logger: logger, Open: func() bool {
		open, err := store.Bool("web.remote_config_writes")
		return err == nil && open
	}})
	if err != nil {
		return nil, err
	}
	ln, err := listenWeb(addr, logger)
	if err != nil {
		return nil, err
	}
	return &webServer{handler: handler, ln: ln, log: logger}, nil
}

// listenWeb listens for the web UI on addr, or on a free port of its host
// when something else has the port.
func listenWeb(addr string, logger *slog.Logger) (net.Listener, error) {
	warnAddress(logger, addr)
	ln, err := net.Listen("tcp", addr)
	if portTaken(err) {
		// Something else has the port: the daemon still starts, on a port of
		// its own, which endmin web finds.
		if host, _, splitErr := net.SplitHostPort(addr); splitErr == nil {
			logger.Warn("the web UI's port is taken, so it listens on another", "addr", addr)
			ln, err = net.Listen("tcp", net.JoinHostPort(host, "0"))
		}
	}
	if err != nil {
		return nil, fmt.Errorf("listen for the web UI on %s: %w", addr, err)
	}
	logger.Info("endmin web UI listening", "addr", ln.Addr().String())
	return ln, nil
}

// run serves the web UI on this machine until ctx ends, on whichever
// listener it has: Rebind moves it to another address meanwhile.
func (w *webServer) run(ctx context.Context) error {
	errs := make(chan error, 1)
	w.mu.Lock()
	w.ctx, w.errs = ctx, errs
	w.startLocked(w.ln)
	w.mu.Unlock()
	select {
	case <-ctx.Done():
		w.wg.Wait()
		return nil
	case err := <-errs:
		return err
	}
}

func (w *webServer) startLocked(ln net.Listener) {
	if w.stop != nil {
		w.stop()
	}
	ctx, stop := context.WithCancel(w.ctx)
	w.ln, w.stop = ln, stop
	w.wg.Go(func() {
		if err := w.serve(ctx, ln, w.handler); err != nil && ctx.Err() == nil {
			select {
			case w.errs <- err:
			default:
			}
		}
	})
}

// Rebind moves the web UI on this machine to addr, as the web.addr setting
// says now. The old address answers until the new one listens.
func (w *webServer) Rebind(addr string) error {
	if w == nil {
		return nil
	}
	ln, err := listenWeb(addr, w.log)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ctx == nil {
		old := w.ln
		w.ln = ln
		return old.Close()
	}
	w.startLocked(ln)
	return nil
}

// serve answers ln with handler until ctx ends.
func (w *webServer) serve(ctx context.Context, ln net.Listener, handler http.Handler) error {
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	done := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() { done <- server.Serve(ln) })
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err = server.Shutdown(shutdownCtx)
		cancel()
		wg.Wait()
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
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

// daemonLog is where a daemon a frontend started writes what it logs.
func daemonLog(agentDir string) (io.WriteCloser, error) {
	path := filepath.Join(agentDir, "daemon.log")
	// On Windows the daemon may still hold it; a later start rotates it.
	rotateErr := storage.Rotate(path, maxLogSize, time.Now())
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, errors.Join(err, rotateErr)
	}
	return file, nil
}

// pprofEnv names the address the daemon serves its profiles on, such as
// 127.0.0.1:6060; unset serves none.
const pprofEnv = "ENDMIN_PPROF"

const errorKey = "error"

// servePprof serves the Go profiles on the address in pprofEnv until ctx ends,
// so the memory of a running daemon can be measured.
func servePprof(ctx context.Context, logger *slog.Logger) {
	addr := strings.TrimSpace(os.Getenv(pprofEnv))
	if addr == "" {
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		logger.Warn("serve profiles", "addr", addr, errorKey, err)
		return
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	serveCtx, stop := context.WithCancel(ctx)
	var closed sync.WaitGroup
	closed.Add(1)
	defer closed.Wait()
	defer stop()
	go func() {
		defer closed.Done()
		<-serveCtx.Done()
		if err := srv.Close(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warn("close profiles", errorKey, err)
		}
	}()
	logger.Info("serving profiles", "addr", ln.Addr().String())
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Warn("serve profiles", errorKey, err)
	}
}
