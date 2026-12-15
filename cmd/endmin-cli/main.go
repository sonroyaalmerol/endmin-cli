package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyinstall"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyoauth"
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/session"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui"
	"github.com/sonroyaalmerol/endmin-cli/rpc"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

var version = "dev"

// acpProviderName is the provider name an ephemeral --acp-command agent is
// registered under, so its models read "acp/default" like every other model.
const acpProviderName = "acp"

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
		case "config":
			return runConfig(args[1:], os.Stdin, os.Stdout)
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
	_, err := fmt.Fprintln(os.Stderr, `usage: endmin-cli [flags] [prompt]
       endmin-cli mcp-bridge --socket <path>
       endmin-cli workflow export [--all] [--knowledge] [--agent-dir <path>] <run-id> <dir>
       endmin-cli workflow ls [--agent-dir <path>] <vpath>
       endmin-cli workflow cat [--agent-dir <path>] <vpath>
       endmin-cli config ls|get|set|unset|secret|models|import [--agent-dir <path>]
       endmin-cli version

The settings live in <agent-dir>/settings.db (--agent-dir, ENDMIN_DIR or ~/.endmin-cli).
Every flag overrides its setting for this process only; the db stays the source of truth.
The config subcommand reads and writes those settings; run endmin-cli config help for details.
The interactive UI starts when stdin and stdout are both terminals; otherwise endmin-cli speaks JSON-RPC.

flags:
  --rpc                    force the JSON-RPC protocol over stdin and stdout
  --tui                    force the interactive terminal UI
  -c, --continue           resume the most recent terminal session in the working directory
  -r, --resume             pick a past terminal session to resume
  --cwd <path>             working directory for the terminal UI (default: the current directory)
  --model <name>           default model, named <provider>/<id> (default: the settings db)
  --acp-command <cmd>      register an ephemeral acp provider that runs cmd
  --acp-arg <arg>          argument for --acp-command, repeatable
  --effort <name>          default effort level (default: the settings db)
  --add-dir <path>         additional working directory, repeatable (default: the settings db)`)
	return err
}

type serveMode int

const (
	serveRPC serveMode = iota
	serveTUI
)

func chooseMode(rpc, tui, stdinTTY, stdoutTTY bool) (serveMode, error) {
	if rpc && tui {
		return serveRPC, errors.New("--rpc and --tui are mutually exclusive")
	}
	if rpc {
		return serveRPC, nil
	}
	if tui {
		return serveTUI, nil
	}
	if stdinTTY && stdoutTTY {
		return serveTUI, nil
	}
	return serveRPC, nil
}

func checkResumeFlags(mode serveMode, cont, res bool) error {
	if cont && res {
		return errors.New("--continue and --resume are mutually exclusive")
	}
	if mode == serveRPC && (cont || res) {
		return errors.New("--continue/--resume require the terminal UI")
	}
	return nil
}

func registerResumeFlags(flags *flag.FlagSet, cont, res *bool) {
	flags.BoolVar(cont, "continue", false, "resume the most recent terminal session in the working directory")
	flags.BoolVar(cont, "c", false, "shorthand for --continue")
	flags.BoolVar(res, "resume", false, "pick a past terminal session to resume")
	flags.BoolVar(res, "r", false, "shorthand for --resume")
}

func isTTY(file *os.File) bool {
	fd := file.Fd()
	return isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd)
}

func openTUILog(agentDir string) (*os.File, error) {
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(agentDir, "endmin-cli.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
}

// acpProvider turns --acp-command and --acp-arg into one ephemeral acp provider.
// The command is split like a shell word list; the repeatable --acp-arg values
// follow the arguments written in the command itself.
func acpProvider(command string, args []string) (modelconfig.Provider, error) {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return modelconfig.Provider{}, errors.New("--acp-command is required when registering an acp provider")
	}
	return modelconfig.Provider{
		Kind:    modelconfig.ProviderKindACP,
		Command: fields[0],
		Args:    append(slices.Clone(fields[1:]), args...),
	}, nil
}

// acpOption registers acpProvider for this process only, so it is never written
// back to the settings db, and it is addressed like any other model source: its
// models read "acp/<id>".
func acpOption(command string, args []string) (core.Option, error) {
	provider, err := acpProvider(command, args)
	if err != nil {
		return nil, err
	}
	return core.WithProvider(acpProviderName, provider), nil
}

// defaultModelKey is the model an ephemeral acp provider serves when the caller
// named no --model: the ACP agent's own "default" model.
func defaultModelKey() string {
	return acpProviderName + "/default"
}

func runServe(args []string) (err error) {
	flags := flag.NewFlagSet("endmin-cli", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.String("agy", "", "path to the agy binary (default: the settings db)")
	agentDir := flags.String("agent-dir", "", "agent state directory")
	modelFlag := flags.String("model", "", "default model as <provider>/<id> (default: the settings db)")
	acpCommand := flags.String("acp-command", "", "register an ephemeral acp provider that runs this command")
	var acpArgs stringList
	flags.Var(&acpArgs, "acp-arg", "argument for --acp-command, repeatable")
	flags.String("effort", "", "default effort level (default: the settings db)")
	flags.Duration("permission-timeout", 0, "permission response timeout (default: the settings db)")
	flags.Duration("cancel-grace", 0, "cancel grace period (default: the settings db)")
	flags.Bool("fs", false, "advertise ACP file system capabilities (default: the settings db)")
	flags.String("log-level", "", "log level: debug, info, warn or error (default: the settings db)")
	flags.Var(&stringList{}, "add-dir", "additional working directory, repeatable (default: the settings db)")
	rpcMode := flags.Bool("rpc", false, "force the JSON-RPC protocol over stdin and stdout")
	tuiMode := flags.Bool("tui", false, "force the interactive terminal UI")
	cwd := flags.String("cwd", "", "working directory for the terminal UI (default: the current directory)")
	var continueSession, resumeSession bool
	registerResumeFlags(flags, &continueSession, &resumeSession)
	if err := flags.Parse(args); err != nil {
		return err
	}
	mode, err := chooseMode(*rpcMode, *tuiMode, isTTY(os.Stdin), isTTY(os.Stdout))
	if err != nil {
		return err
	}
	if err := checkResumeFlags(mode, continueSession, resumeSession); err != nil {
		return err
	}
	agentDirPath := strings.TrimSpace(*agentDir)
	if agentDirPath == "" {
		agentDirPath, err = core.DefaultAgentDir()
		if err != nil {
			return err
		}
	}
	var logOut io.Writer = os.Stderr
	var logFile *os.File
	if mode == serveTUI {
		logFile, err = openTUILog(agentDirPath)
		if err != nil {
			return err
		}
		defer func() {
			err = errors.Join(err, logFile.Close())
		}()
		logOut = logFile
	}
	store, err := openSettings(agentDirPath, flags, logOut)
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
	logger, err := newLogger(logLevel, logOut)
	if err != nil {
		return err
	}
	// The signal context is installed before the agy lifecycle runs, so Ctrl+C or
	// SIGTERM cancels an in-flight download, installer or update subprocess.
	signals := serveSignals()
	if mode == serveTUI {
		signals = tuiSignals()
	}
	ctx, stop := signal.NotifyContext(context.Background(), signals...)
	defer stop()
	agyPath, err := store.String("agy.path")
	if err != nil {
		return err
	}
	acpTarget := strings.TrimSpace(*acpCommand)
	if acpTarget == "" {
		agyPath, err = ensureAgy(ctx, agentDirPath, store, logger)
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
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
	flagModel := modelconfig.NormalizeModelKey(*modelFlag)
	if acpTarget != "" {
		option, err := acpOption(acpTarget, acpArgs)
		if err != nil {
			return err
		}
		options = append(options, option)
		if flagModel == "" {
			flagModel = defaultModelKey()
		}
	}
	if flagModel != "" {
		options = append(options, core.WithModel(flagModel))
	}
	if fileSystem {
		options = append(options, core.WithFileSystem(true))
	}
	c, err := core.New(options...)
	if err != nil {
		return err
	}
	if mode == serveTUI {
		err = runTUI(ctx, c, store, agentDirPath, *cwd, flagModel, agyPath, strings.Join(flags.Args(), " "), continueSession, resumeSession)
	} else {
		done := make(chan error, 1)
		go func() {
			done <- rpc.ServeWithOptions(ctx, os.Stdin, os.Stdout, c, rpc.Options{Settings: store, Model: flagModel})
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
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer shutdownCancel()
	defer basepkg.JoinErr(&err, func() error {
		return c.Close(shutdownCtx)
	})
	return err
}

func runTUI(ctx context.Context, c *core.Core, store *settings.Store, agentDir, cwd, pin, agyPath, prompt string, cont, res bool) error {
	if cwd == "" {
		value, err := os.Getwd()
		if err != nil {
			return err
		}
		cwd = value
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		return err
	}
	model := ""
	if primary := cfg.Chain(role.Primary); len(primary) > 0 {
		model = primary[0]
	}
	effort, err := store.String("default.effort")
	if err != nil {
		return err
	}
	addDirs, err := store.List("add_dirs")
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	clientID := strings.TrimSpace(os.Getenv("ENDMIN_ANTIGRAVITY_CLIENT_ID"))
	if clientID == "" {
		clientID = agyoauth.ConsumerClientID
	}
	secret := strings.TrimSpace(os.Getenv("ENDMIN_ANTIGRAVITY_CLIENT_SECRET"))
	service := configops.New(store, agentDir, home, agyoauth.NewSource(clientID, secret, agyPath))
	return tui.Run(ctx, tui.Options{
		Backend:  tui.CoreBackend(c),
		Cwd:      cwd,
		AddDirs:  addDirs,
		Model:    model,
		Pin:      pin,
		Effort:   effort,
		Prompt:   prompt,
		Version:  version,
		Sessions: &session.Store{Dir: filepath.Join(agentDir, "sessions")},
		Continue: cont,
		Resume:   res,
		AgentDir: agentDir,
		Config:   service,
	}, os.Stdin, os.Stdout)
}

// ensureAgy runs the agy lifecycle for a serving process: it installs agy with the
// official installer when it is missing and updates it when the interval elapsed.
// It returns the resolved binary path, or an empty string when nothing was
// resolved, so the caller can still start with the host default.
func ensureAgy(ctx context.Context, agentDir string, store *settings.Store, logger *slog.Logger) (string, error) {
	agyPath, err := store.String("agy.path")
	if err != nil {
		return "", err
	}
	autoInstall, err := store.Bool("agy.auto_install")
	if err != nil {
		return "", err
	}
	autoUpdate, err := store.Bool("agy.auto_update")
	if err != nil {
		return "", err
	}
	updateInterval, err := store.Duration("agy.update_interval")
	if err != nil {
		return "", err
	}
	retryInterval, err := store.Duration("agy.retry_interval")
	if err != nil {
		return "", err
	}
	installBaseURL, err := store.String("agy.install_base_url")
	if err != nil {
		return "", err
	}
	result := agyinstall.NewManager().Ensure(ctx, agyinstall.Config{
		AgentDir:       agentDir,
		AgyPath:        agyPath,
		AutoInstall:    autoInstall,
		AutoUpdate:     autoUpdate,
		UpdateInterval: updateInterval,
		RetryInterval:  retryInterval,
		InstallBaseURL: installBaseURL,
		Logger:         logger,
	})
	return result.AgyPath, nil
}

func openSettings(agentDir string, flags *flag.FlagSet, logOut io.Writer) (*settings.Store, error) {
	base, err := settings.Open(agentDir)
	if err != nil {
		return nil, err
	}
	migrationLogger := slog.New(slog.NewTextHandler(logOut, &slog.HandlerOptions{Level: slog.LevelInfo}))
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
	ctx, stop := signal.NotifyContext(context.Background(), bridgeSignals()...)
	defer stop()
	return workflow.RunBridge(ctx, *socket, token, os.Stdin, os.Stdout)
}

func newLogger(level string, out io.Writer) (*slog.Logger, error) {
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
	return slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: parsed})), nil
}
