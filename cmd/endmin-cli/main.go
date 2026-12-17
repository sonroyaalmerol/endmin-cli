package main

import (
	"context"
	"encoding/json"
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
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/desktop"
	"github.com/sonroyaalmerol/endmin-cli/internal/housekeep"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	tuipkg "github.com/sonroyaalmerol/endmin-cli/internal/tui"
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
	// ssh runs this program as its askpass helper with only the prompt as
	// an argument; the environment the ssh executor set says so.
	if _, ok := os.LookupEnv(remote.AskpassEnv); ok && os.Getenv("SSH_ASKPASS_REQUIRE") == "force" {
		if err := remote.RunAskpass(os.Stdout); err != nil {
			os.Exit(1)
		}
		return
	}
	// Without it, even git status writes to the index of the project.
	if err := os.Setenv("GIT_OPTIONAL_LOCKS", "0"); err != nil {
		os.Exit(1)
	}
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
		case "daemon":
			return runDaemon(args[1:])
		case "web":
			return runWeb(args[1:])
		case "workflow":
			return runWorkflow(args[1:])
		case "config":
			return runConfig(args[1:], os.Stdin, os.Stdout)
		case "memory":
			return runMemory(args[1:], os.Stdin, os.Stdout)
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
       endmin-cli daemon [run|install|uninstall|status|stop] [--agent-dir <path>]
       endmin-cli web [--agent-dir <path>]
       endmin-cli mcp-bridge --socket <path>
       endmin-cli workflow export [--all] [--agent-dir <path>] <run-id> <dir>
       endmin-cli workflow ls [--agent-dir <path>] <vpath>
       endmin-cli workflow cat [--agent-dir <path>] <vpath>
       endmin-cli config ls|get|set|unset|secret|models|import [--agent-dir <path>]
       endmin-cli memory show|set-instructions|set-rule|consolidate|clear [--agent-dir <path>]
       endmin-cli version

The settings live in <agent-dir>/settings.db (--agent-dir, ENDMIN_DIR or ~/.endmin-cli).
Every flag overrides its setting for this process only; the db stays the source of truth.
The config subcommand reads and writes those settings; run endmin-cli config help for details.
The memory subcommand reads and curates the persistent user and repo memory in
<agent-dir>/memory.db, which never lives inside a project repository.
The interactive UI starts when stdin and stdout are both terminals; otherwise endmin-cli speaks JSON-RPC.
The terminal UI and the web UI are frontends of one daemon, which keeps the runs going when they
close; the terminal UI starts the daemon when none runs. daemon install starts it at login instead,
and web opens its web UI. Flags that change the daemon itself, such as --acp-command, go to daemon.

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

// maxLogSize is how large endmin-cli.log gets before the next start sets it
// aside; old ones are compressed and then deleted.
const maxLogSize = 5 << 20

func openTUILog(agentDir string) (*os.File, error) {
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(agentDir, "endmin-cli.log")
	// On Windows another endmin-cli may hold it open; a later start rotates it.
	rotateErr := housekeep.Rotate(path, maxLogSize, time.Now())
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, errors.Join(err, rotateErr)
	}
	return file, nil
}

// acpProvider turns --acp-command and --acp-arg into one ephemeral acp provider.
// The command is split like a shell word list; the repeatable --acp-arg values
// follow the arguments written in the command itself.
func acpProvider(command string, args []string) (spec.Provider, error) {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return spec.Provider{}, errors.New("--acp-command is required when registering an acp provider")
	}
	return spec.Provider{
		Kind:    spec.ProviderKindACP,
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
	agentDirPath, err := resolveAgentDir(*agentDir)
	if err != nil {
		return err
	}
	if mode == serveTUI {
		if err := checkFrontendFlags(flags); err != nil {
			return err
		}
		return runFrontend(flags, agentDirPath, *cwd, spec.NormalizeModelKey(*modelFlag), strings.Join(flags.Args(), " "), continueSession, resumeSession)
	}
	var logOut io.Writer = os.Stderr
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
	ctx, stop := signal.NotifyContext(context.Background(), serveSignals()...)
	defer stop()
	agyPath, err := store.String("agy.path")
	if err != nil {
		return err
	}
	acpTarget := strings.TrimSpace(*acpCommand)
	if acpTarget == "" {
		agyPath, err = settings.EnsureAgy(ctx, agentDirPath, store, logger)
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
	flagModel := spec.NormalizeModelKey(*modelFlag)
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
	done := make(chan error, 1)
	go func() {
		done <- core.ServeRPC(ctx, os.Stdin, os.Stdout, c, core.RPCOptions{Settings: store, Model: flagModel})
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
	defer basepkg.JoinErr(&err, func() error {
		return c.Close(shutdownCtx)
	})
	return err
}

// daemonOnly are the flags that change the daemon, which a frontend cannot.
var daemonOnly = []string{"acp-command", "acp-arg", "agy", "permission-timeout", "cancel-grace", "fs", "log-level"}

func checkFrontendFlags(flags *flag.FlagSet) error {
	var err error
	flags.Visit(func(f *flag.Flag) {
		if slices.Contains(daemonOnly, f.Name) && err == nil {
			err = fmt.Errorf("--%s changes the daemon: pass it to endmin-cli daemon", f.Name)
		}
	})
	return err
}

// runFrontend runs the terminal UI on the daemon of agentDir.
func runFrontend(flags *flag.FlagSet, agentDir, cwd, pin, prompt string, cont, res bool) (err error) {
	logFile, err := openTUILog(agentDir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, logFile.Close()) }()
	ctx, stop := signal.NotifyContext(context.Background(), tuiSignals()...)
	defer stop()
	if cwd == "" {
		if cwd, err = os.Getwd(); err != nil {
			return err
		}
	}
	connectCtx, cancel := context.WithTimeout(ctx, startWait+5*time.Second)
	defer cancel()
	c, err := connect(connectCtx, agentDir, "tui")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, c.Close()) }()
	// The terminal reads all of these from the copy the daemon keeps current.
	for _, topic := range []struct{ name, key string }{
		{wire.TopicConfig, ""}, {wire.TopicSessions, ""}, {wire.TopicRuns, ""}, {wire.TopicWorkspace, cwd},
	} {
		if err := c.Watch(connectCtx, topic.name, topic.key); err != nil {
			return err
		}
	}
	cfg := c.Config()
	model := ""
	for _, slot := range cfg.Chains {
		if slot.Name == spec.Primary.String() && len(slot.List) > 0 {
			model = slot.List[0]
		}
	}
	effort, addDirs := settingOf(cfg, "default.effort"), []string(nil)
	if raw := settingOf(cfg, "add_dirs"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &addDirs); err != nil {
			return fmt.Errorf("settings: add_dirs: %w", err)
		}
	}
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "effort":
			effort = f.Value.String()
		case "add-dir":
			addDirs = []string(*f.Value.(*stringList))
		}
	})
	return tuipkg.Run(ctx, tuipkg.Options{
		Backend:  c.Backend(),
		Cwd:      cwd,
		AddDirs:  addDirs,
		Model:    model,
		Pin:      pin,
		Effort:   effort,
		Prompt:   prompt,
		Version:  version,
		Files:    c.Files,
		Branch:   c.Branch,
		IsDir:    func(string) bool { return true },
		Skills:   c.Skills,
		Sessions: c.SessionStore(),
		Continue: cont,
		Resume:   res,
		AgentDir: c.Hello().AgentDir,
		Config:   c.ConfigService(),
		OpenURL:  desktop.OpenURL,
		Copy:     desktop.Copy,
		Metrics:  c.MetricsSource(),
	}, os.Stdin, os.Stdout)
}

func settingOf(cfg wire.Config, key string) string {
	for _, entry := range cfg.Settings {
		if entry.Key == key {
			return entry.Value
		}
	}
	return ""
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
	token := os.Getenv(core.BridgeTokenEnv)
	ctx, stop := signal.NotifyContext(context.Background(), bridgeSignals()...)
	defer stop()
	return core.RunBridge(ctx, *socket, token, os.Stdin, os.Stdout)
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
