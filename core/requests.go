package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/undo"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/programs"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets/scan"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const CmdGitInit = "git-init"

const (
	gitInitYes      = "Make it a repository"
	gitInitWithout  = "Make it a repository, without those files"
	gitInitWith     = "Make it a repository, with those files as well"
	gitInitNo       = "Leave it as it is"
	gitInitAlready  = "This project is in a Git repository already."
	gitInitIdentity = "Git does not know whose commits these are. Run these two, with your own name and address, and then /" + CmdGitInit + " again:\n\n  git config --global user.name \"Your Name\"\n  git config --global user.email you@example.com"
	gitInitNote     = "[The user made the project a Git repository with /" + CmdGitInit + ": it has %s on the current branch, and Git tools work now.]\n\n"
	gitInitLarge    = "This folder is too large, or holds your home folder, so its files were not all recorded. Run git init yourself and choose what to add."
)

func (h *Host) requestGitInit() {
	h.spawn(func() {
		if !h.changes.BeginAsk() {
			return
		}
		defer h.changes.EndAsk()
		err := h.gitInit(askUser(h.driverCtx))
		switch {
		case err == nil || h.driverCtx.Err() != nil:
		case errors.Is(err, snapshots.ErrRepository):
			h.Notify(LevelInfo, gitInitAlready)
		case errors.Is(err, snapshots.ErrNotScanned):
			h.Notify(LevelWarning, gitInitLarge)
		default:
			h.emitError(h.SessionID(), "/"+CmdGitInit+": "+err.Error())
		}
	})
}

func (h *Host) gitInit(ctx context.Context) error {
	workspace := h.changes.Recorded(ctx)
	if workspace == nil {
		return fmt.Errorf(undo.NotRecordedFmt, CmdGitInit)
	}
	if h.queue.Busy() || h.jobs.Pending() != nil {
		h.Notify(LevelWarning, fmt.Sprintf(undo.BusyFmt, CmdGitInit))
		return nil
	}
	history, err := workspace.History(ctx)
	if err != nil {
		return err
	}
	if len(history.Commits) == 0 {
		h.Notify(LevelInfo, "There are no files here yet. git init starts an empty repository.")
		return nil
	}
	private, err := privateFiles(ctx, history)
	if err != nil {
		return err
	}
	if !h.HasUI() {
		return errors.New("it needs someone to answer")
	}
	question := fmt.Sprintf("Make %s a Git repository? What was recorded of it becomes %s by you:\n\n%s",
		history.Root, undo.Count(len(history.Commits), "commit"), undo.Listed(describeCommits(history.Commits)))
	options := []string{gitInitYes, gitInitNo}
	if len(private) > 0 {
		question += "\n\nThese files may hold secrets, which would stay in the history for good:\n" + undo.Listed(private)
		options = []string{gitInitWithout, gitInitWith, gitInitNo}
	}
	var answer string
	var ok bool
	h.changes.AskOpen(func() { answer, ok = h.Select(ctx, question, options) })
	if !ok || answer == gitInitNo || !slices.Contains(options, answer) {
		return nil
	}
	var leaveOut []string
	if answer == gitInitWithout {
		for _, line := range private {
			name, _, _ := strings.Cut(line, privateSeparator)
			leaveOut = append(leaveOut, strings.TrimSpace(name))
		}
	}
	h.enqueue(conversation.Item{Do: func(ctx context.Context) error {
		made, err := workspace.Adopt(ctx, history, leaveOut)
		if errors.Is(err, snapshots.ErrNoIdentity) {
			h.Notify(LevelWarning, gitInitIdentity)
			return nil
		}
		if err != nil {
			return fmt.Errorf("/%s: %w; the folder is as it was", CmdGitInit, err)
		}
		text := fmt.Sprintf("%s is a Git repository now, with %s.", history.Root, undo.Count(len(made), "commit"))
		if len(leaveOut) > 0 {
			text += " " + undo.Count(len(leaveOut), "file") + " that may hold secrets stayed out; .gitignore names them."
		}
		h.Notify("success", text)
		h.addNote(fmt.Sprintf(gitInitNote, undo.Count(len(made), "commit")))
		return nil
	}})
	return nil
}

func describeCommits(commits []snapshots.Commit) []string {
	lines := make([]string, len(commits))
	for i, commit := range commits {
		lines[i] = fmt.Sprintf("  %s  %s (%s)", commit.At.Local().Format("2006-01-02 15:04"), commit.Subject, undo.Count(commit.Files, "file"))
	}
	slices.Reverse(lines)
	return lines
}

const privateSeparator = " — "

var privateNames = []string{".env", ".env.*", "*.env", "*.pem", "*.key", "*.p12", "*.pfx", "*.jks", "*.keystore", "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", ".netrc", ".npmrc", ".pypirc", "credentials", "credentials.json", "*.kubeconfig", "kubeconfig"}

var exampleNames = []string{"*.example", "*.sample", "*.template", "*.dist", "*.pub"}

func privateFiles(ctx context.Context, history *snapshots.History) ([]string, error) {
	found := map[string]string{}
	err := history.Inspect(ctx, func(name string, data []byte) {
		if found[name] != "" {
			return
		}
		lower := strings.ToLower(path.Base(name))
		matches := func(pattern string) bool {
			ok, err := path.Match(pattern, lower)
			return err == nil && ok
		}
		switch {
		case slices.ContainsFunc(exampleNames, matches):
		case slices.ContainsFunc(privateNames, matches):
			found[name] = "by its name"
		default:
			if suspects := scan.Scan(name, string(data)); len(suspects) > 0 {
				found[name] = suspects[0].Kind
			}
		}
	})
	if err != nil {
		return nil, err
	}
	lines := make([]string, 0, len(found))
	for name, why := range found {
		lines = append(lines, "  "+name+privateSeparator+why)
	}
	slices.Sort(lines)
	return lines, nil
}

const (
	optionInstall = "Install it"
	optionRetry   = "I installed it, go on"
	optionWithout = "Go on without it"

	installTimeout = 20 * time.Minute
)

type programRequests struct {
	mu       sync.Mutex
	declined map[string]error
}

var errProgramMissing = errors.New("it is not installed")

var programUses = map[string]string{
	"git":      "The command needs it.",
	"ssh":      "It is how other machines are reached.",
	"bash":     "It is the shell that commands are run with.",
	"pytest":   "This project's Python tests run with it.",
	"task":     "It runs the project's Taskfile.",
	"go":       "This project's checks run with it.",
	"node":     "This project's checks run with it.",
	"npm":      "This project's checks run with it.",
	"cargo":    "This project's checks run with it.",
	"make":     "This project's checks run with it.",
	"xclip":    "It is how files and images are read from the clipboard.",
	"wl-paste": "It is how files and images are read from the clipboard.",
}

func (h *Host) getProgram(ctx context.Context, name string) error {
	if programs.Locate(name) {
		return nil
	}
	program, known := programs.Find(filepath.Base(name))
	if !known {
		return fmt.Errorf("%s: %w", name, errProgramMissing)
	}
	defer base.Waiting(ctx)()
	h.programs.mu.Lock()
	defer h.programs.mu.Unlock()
	if err := h.programs.declined[program.Name]; err != nil {
		return err
	}
	if programs.Locate(name) {
		return nil
	}
	err := h.askToInstall(ctx, program, name)
	if err != nil && ctx.Err() == nil {
		if h.programs.declined == nil {
			h.programs.declined = map[string]error{}
		}
		h.programs.declined[program.Name] = err
	}
	return err
}

func (h *Host) askToInstall(ctx context.Context, program programs.Program, name string) error {
	byHand := fmt.Errorf("%s: %w; it can be had from %s", program.Name, errProgramMissing, program.Page)
	if h.opts.NoInstalls {
		return byHand
	}
	command, can := program.Install(programs.Here())
	problem := ""
	if can && command.Elevation == programs.Own {
		h.Notify(LevelInfo, "Installing "+program.Name+", which is missing: "+command.String())
		problem = h.install(ctx, program, command)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case programs.Locate(name):
			h.Notify("success", program.Name+" is installed")
			return nil
		}
	}
	if !h.HasUI() {
		if problem != "" {
			return fmt.Errorf("%w. %s", byHand, problem)
		}
		return byHand
	}
	advised := false
	for {
		title := program.Name + " is not installed. " + cmp.Or(programUses[program.Name], "A command of this session needs it.")
		if problem != "" {
			title = problem
		}
		if (!can || problem != "") && !advised {
			advised = true
			if advice := h.installAdvice(ctx, program, command, problem); advice != "" {
				title += "\n\nTechnician advice\n" + advice
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		options := []string{optionRetry, optionWithout}
		if can && problem == "" {
			options = []string{optionInstall, optionRetry, optionWithout}
			title += strings.TrimRight("\n\nInstall it with this command?\n\n"+command.String()+"\n\n"+command.Asks(), "\n")
		} else {
			title += "\n\nGet it from " + program.Page + ", then go on."
		}
		answer, ok := h.Select(risk.With(ctx, risk.Medium), title, options)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case ok && answer == optionInstall:
			problem = h.install(ctx, program, command)
		case ok && answer == optionRetry:
			problem = program.Name + " still cannot be found. It may be in a folder that is not on PATH; starting endmin again after installing it helps then."
		default:
			return fmt.Errorf("%s: %w, and the user goes on without it", program.Name, errProgramMissing)
		}
		if programs.Locate(name) {
			h.Notify("success", program.Name+" is installed")
			return nil
		}
	}
}

func (h *Host) install(ctx context.Context, program programs.Program, command programs.Command) string {
	h.SetStatus("install", "installing "+program.Name)
	defer h.SetStatus("install", "")
	ctx = base.WithProgramGetter(ctx, nil)
	code, output, err := h.runInstall(ctx, command)
	switch {
	case err != nil:
		return "The install could not be run: " + err.Error()
	case code == 0 && command.Argv[0] == "xcode-select":
		return "macOS opens a window that installs the command line tools, git among them. Go on here once it is done."
	case code != 0:
		return strings.TrimSpace(fmt.Sprintf("Installing %s did not work (exit %d).\n%s", program.Name, code, base.Clip(strings.TrimSpace(output), 1500)))
	}
	return program.Name + " was installed, but this session cannot find it yet. Starting endmin again helps."
}

func (h *Host) runInstall(ctx context.Context, command programs.Command) (code int, output string, err error) {
	if command.Elevation != programs.Sudo {
		result, err := process.RunCommand(ctx, "", command.Run(), h.opts.Env, installTimeout, 1<<20)
		if err == nil && result.TimedOut {
			err = fmt.Errorf("it did not finish within %s", installTimeout)
		}
		return result.Code, result.Stderr + "\n" + result.Stdout, err
	}
	executor := &remote.Executor{Runner: execrun.Runner{Env: h.opts.Env}, Vault: h.vault, ToModel: h.toModel, Approver: h}
	if self, err := os.Executable(); err == nil {
		executor.Askpass = []string{self}
	}
	profile, err := executor.Profile(ctx, remote.Target{})
	if err != nil {
		return 0, "", err
	}
	result, err := executor.Run(ctx, remote.Target{}, profile.Dialect.Command(command.Run()...), installTimeout)
	if err == nil && result.TimedOut {
		err = fmt.Errorf("it did not finish within %s", installTimeout)
	}
	return result.Code, result.Stderr + "\n" + result.Stdout, err
}

const CmdSecrets = "secrets"

func (h *Host) requestSecrets() {
	if !h.HasUI() {
		h.emitError(h.SessionID(), "/"+CmdSecrets+" needs someone to answer")
		return
	}
	if !h.reviewing.CompareAndSwap(false, true) {
		return
	}
	if !h.spawn(func() {
		defer h.reviewing.Store(false)
		h.vault.Review(askUser(h.driverCtx))
	}) {
		h.reviewing.Store(false)
	}
}

type operator struct{ *Host }

func (o operator) Select(ctx context.Context, title string, options []string) (string, bool) {
	return o.Host.Select(context.WithValue(ctx, aboutSecret{}, true), title, options)
}

func (o operator) AskSecret(ctx context.Context, title string) (string, bool) {
	answer, ok := o.requestUI(ctx, "secret", func(id string) uiRequest {
		return uiRequest{RequestID: id, Kind: "secret", Title: title}
	})
	return answer.value, ok && answer.ok
}

func (o operator) ClassifySecrets(ctx context.Context, cases []secrets.Case) ([]secrets.Ruling, error) {
	asked := make([]classifier.SecretCase, len(cases))
	for i, c := range cases {
		asked[i] = classifier.SecretCase{ID: c.ID, Kind: c.Kind, Source: c.Source, Looks: c.Looks, Context: c.Context}
	}
	answers, err := classifier.NewScopeChecker(o.opts.Models, o.Host).Secrets(ctx, asked)
	if err != nil {
		return nil, err
	}
	rulings := make([]secrets.Ruling, len(answers))
	for i, a := range answers {
		rulings[i] = secrets.Ruling{ID: a.ID, Secret: a.Secret, Reason: a.Reason}
	}
	return rulings, nil
}

func (o operator) Go(fn func(ctx context.Context)) bool {
	return o.spawn(func() { fn(o.driverCtx) })
}

func newVault(h *Host) *secrets.Keeper {
	keeper := secrets.NewKeeper(operator{h}, h.opts.AgentDir, h.log)
	providers := spec.BuiltinProviders()
	for name, provider := range h.models().Providers {
		providers[name] = provider
	}
	for name, provider := range providers {
		keyName := name + "_api_key"
		if provider.APIKeyEnv != "" {
			keeper.Protect(keyName, os.Getenv(provider.APIKeyEnv))
		}
		if h.opts.Secrets == nil {
			continue
		}
		if value, ok, err := h.opts.Secrets.Secret(settings.ProviderSecretName(name)); err == nil && ok {
			keeper.Protect(keyName, value)
		}
		source, ok := h.opts.Secrets.(llm.AccountSource)
		if !ok {
			continue
		}
		accounts, err := source.Accounts(name)
		if err != nil {
			continue
		}
		for _, account := range accounts {
			value, ok, err := h.opts.Secrets.Secret(settings.AccountSecretName(name, account))
			if err != nil || !ok {
				continue
			}
			keeper.Protect(keyName, value)
		}
	}
	return keeper
}

const secretsInChat = "Passwords, tokens and keys are never asked for in the chat, where every model reads them and the conversation keeps them. Ask for each with secret_request and write {{secret:NAME}} where it goes. Where you have no secret_request, hand the work that needs it to ops_task, whose technician asks for it that way."

func (h *Host) asksForSecrets(ctx context.Context, text string) bool {
	found := conversation.SecretAsks(text)
	if len(found) == 0 {
		return false
	}
	struck, err := classifier.NewScopeChecker(h.models(), h).NotSecretAsks(ctx, text, found)
	if err != nil {
		return true
	}
	for _, s := range struck {
		if !s {
			return true
		}
	}
	return false
}

func (h *Host) keepSecretsOutOfChat(reply string) {
	if len(conversation.SecretAsks(reply)) == 0 {
		return
	}
	h.spawn(func() {
		if h.asksForSecrets(h.driverCtx, reply) {
			h.enqueue(conversation.Item{Text: secretsInChat, Governance: true})
		}
	})
}
