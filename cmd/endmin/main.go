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
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/gorun"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/cli"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/desktop"
	tuipkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

var version = "dev"

// acpProviderName is the provider name an ephemeral --acp-command agent is
// registered under, so its models read "acp/default" like every other model.
const acpProviderName = "acp"

func main() {
	sandbox.Main()
	gorun.Main()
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
		case "setup":
			return runSetup(args[1:], os.Stdin, os.Stdout)
		case gitCredentialCommand:
			return gitCredential(args[1:], os.Stdin, os.Stdout)
		case "workflow":
			return cli.Workflow(args[1:])
		case "history":
			return cli.History(args[1:])
		case "config":
			return cli.Config(context.Background(), args[1:], os.Stdin, os.Stdout)
		case "mem":
			return cli.Mem(context.Background(), args[1:], os.Stdin, os.Stdout)
		case "skills":
			return runSkills(args[1:], os.Stdin, os.Stdout)
		case "metrics":
			return cli.Metrics(args[1:], os.Stdout)
		case "version":
			return printVersion()
		case "help", "-h", "--help":
			return usage()
		}
	}
	return runServe(args)
}

func printVersion() error {
	_, err := fmt.Fprintln(os.Stdout, "endmin "+version)
	return err
}

func usage() error {
	_, err := fmt.Fprintln(os.Stderr, `usage: endmin [flags] [prompt]
       endmin daemon [run|install|uninstall|status|stop] [--agent-dir <path>]
       endmin setup [--agent-dir <path>] [--remote <host>]
       endmin web [--agent-dir <path>] [--remote <host>]
       endmin mcp-bridge --socket <path>
       endmin workflow export [--all] [--agent-dir <path>] <run-id> <dir>
       endmin workflow ls [--agent-dir <path>] <vpath>
       endmin workflow cat [--agent-dir <path>] <vpath>
       endmin history sessions|events|runs|read [--agent-dir <path>]
       endmin config ls|get|set|unset|secret|models|import [--agent-dir <path>]
       endmin mem show|set-instructions|set-rule|read|diff|commit|kv|recall|consolidate|clear|compact|verify|migrate [--agent-dir <path>]
       endmin skills ls|add|rm|update [--agent-dir <path>] [GitHub URL]
       endmin metrics insights [--agent-dir <path>] [--since <duration>] [--json]
       endmin version

The settings live in <agent-dir>/settings.db (--agent-dir, ENDMIN_DIR or ~/.endmin-cli).
Every flag overrides its setting for this process only; the db stays the source of truth.
The config subcommand reads and writes those settings; run endmin config help for details.
The mem subcommand reads and curates the persistent user and repo memory in
<agent-dir>/storage, which never lives inside a project repository.
The interactive UI starts when stdin and stdout are both terminals; otherwise endmin speaks JSON-RPC.
The terminal UI and the web UI are frontends of one daemon, which keeps the runs going when they
close; the terminal UI starts the daemon when none runs. daemon install starts it at login instead,
and web opens its web UI. Flags that change the daemon itself, such as --acp-command, go to daemon.

flags:
  --rpc                    force the JSON-RPC protocol over stdin and stdout
  --tui                    force the interactive terminal UI
  -c, --continue           resume the most recent terminal session in the working directory
  -r, --resume             pick a past terminal session to resume
  --remote <host>          use the daemon of another machine: its name on your tailnet, or host:port
  --cwd <path>             working directory for the terminal UI, on the daemon's machine
                           (default: the current directory, or with --remote the home folder)
  --model <name>           default model, named <provider>/<id> (default: the settings db)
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
	// On Windows another endmin may hold it open; a later start rotates it.
	rotateErr := storage.Rotate(path, maxLogSize, time.Now())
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
	flags := flag.NewFlagSet("endmin", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.String("agy", "", "path to the agy binary (default: the settings db)")
	agentDir := flags.String("agent-dir", "", "agent state directory")
	modelFlag := flags.String("model", "", "default model as <provider>/<id> (default: the settings db)")
	// Flags that change the daemon are known only to say they belong to it.
	flags.String("acp-command", "", "register an ephemeral acp provider that runs this command (endmin daemon only)")
	flags.Var(&cli.Strings{}, "acp-arg", "argument for --acp-command, repeatable (endmin daemon only)")
	flags.String("effort", "", "default effort level (default: the settings db)")
	flags.Duration("permission-timeout", 0, "permission response timeout (default: the settings db)")
	flags.Duration("cancel-grace", 0, "cancel grace period (default: the settings db)")
	flags.Bool("fs", false, "advertise ACP file system capabilities (default: the settings db)")
	flags.String("log-level", "", "log level: debug, info, warn or error (default: the settings db)")
	flags.Var(&cli.Strings{}, "add-dir", "additional working directory, repeatable (default: the settings db)")
	rpcMode := flags.Bool("rpc", false, "force the JSON-RPC protocol over stdin and stdout")
	tuiMode := flags.Bool("tui", false, "force the interactive terminal UI")
	cwd := flags.String("cwd", "", "working directory for the terminal UI (default: the current directory)")
	remote := flags.String("remote", "", remoteUsage)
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
	agentDirPath, err := cli.AgentDir(*agentDir)
	if err != nil {
		return err
	}
	if err := checkFrontendFlags(flags); err != nil {
		return err
	}
	flagModel := spec.NormalizeModelKey(*modelFlag)
	to := where{agentDir: agentDirPath, remote: strings.TrimSpace(*remote)}
	if mode == serveTUI {
		return runFrontend(flags, to, *cwd, flagModel, strings.Join(flags.Args(), " "), continueSession, resumeSession)
	}
	// JSON-RPC on stdin and stdout is one more frontend of the daemon.
	ctx, stop := signal.NotifyContext(context.Background(), process.ShutdownSignals()...)
	defer stop()
	connectCtx, cancel := context.WithTimeout(ctx, startWait+5*time.Second)
	defer cancel()
	c, err := connect(connectCtx, to, "rpc", nil)
	if err != nil {
		return err
	}
	defer basepkg.JoinErr(&err, c.Close)
	return c.RPC(ctx, os.Stdin, os.Stdout, flagModel)
}

// daemonOnly are the flags that change the daemon, which a frontend cannot.
var daemonOnly = []string{"acp-command", "acp-arg", "agy", "permission-timeout", "cancel-grace", "fs", "log-level"}

func checkFrontendFlags(flags *flag.FlagSet) error {
	var err error
	flags.Visit(func(f *flag.Flag) {
		if slices.Contains(daemonOnly, f.Name) && err == nil {
			err = fmt.Errorf("--%s changes the daemon: pass it to endmin daemon", f.Name)
		}
	})
	return err
}

// runFrontend runs the terminal UI on the daemon at to.
func runFrontend(flags *flag.FlagSet, to where, cwd, pin, prompt string, cont, res bool) (err error) {
	logFile, err := openTUILog(to.agentDir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, logFile.Close()) }()
	ctx, stop := signal.NotifyContext(context.Background(), process.TerminalSignals()...)
	defer stop()
	here, err := os.Getwd()
	if err != nil {
		return err
	}
	connectCtx, cancel := context.WithTimeout(ctx, startWait+5*time.Second)
	defer cancel()
	c, err := connect(connectCtx, to, "tui", slog.New(slog.NewTextHandler(logFile, nil)))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, c.Close()) }()
	begin := view.Begin{Cwd: cwd, Pin: pin, Prompt: prompt, Continue: cont, Resume: res}
	if cwd == "" && to.remote == "" {
		// The folder is one of the daemon's machine, which has none of ours.
		begin.Cwd = here
	}
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "effort":
			begin.Effort = f.Value.String()
		case "add-dir":
			begin.AddDirs = []string(*f.Value.(*cli.Strings))
		}
	})
	screen := c.Screen(begin)
	defer screen.Close()
	return tuipkg.Run(ctx, tuipkg.Options{
		Screen:  screen,
		Local:   c.Local(),
		Dir:     here,
		OpenURL: desktop.OpenURL,
		Copy:    desktop.Copy,
	}, os.Stdin, os.Stdout)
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
	ctx, stop := signal.NotifyContext(context.Background(), process.ShutdownSignals()...)
	defer stop()
	return core.RunBridge(ctx, *socket, token, os.Stdin, os.Stdout)
}

// newLevelLogger is a logger whose level can change while it is in use.
func newLevelLogger(level string, out io.Writer) (*slog.Logger, *slog.LevelVar, error) {
	parsed, err := parseLogLevel(level)
	if err != nil {
		return nil, nil, err
	}
	var current slog.LevelVar
	current.Set(parsed)
	return slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: &current})), &current, nil
}

func parseLogLevel(level string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("unknown log level: %s", level)
}
