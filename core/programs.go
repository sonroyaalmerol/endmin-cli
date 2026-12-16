package core

import (
	"context"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/risk"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/programs"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// When a command's program is not installed, the user is asked whether to
// install it, and the command then runs after all. The harness asks, not the
// model, and a password for sudo goes the way every sudo password goes.

const (
	optionInstall = "Install it"
	optionRetry   = "I installed it, go on"
	optionWithout = "Go on without it"

	installTimeout = 20 * time.Minute
)

// programRequests are the programs that were asked about in a session, so
// that nobody is asked twice.
type programRequests struct {
	mu       sync.Mutex
	declined map[string]error
}

var errProgramMissing = errors.New("it is not installed")

// programUses says what a missing program is needed for.
var programUses = map[string]string{
	"git":      "It is what tells the agent what changed in a project, and keeps changes apart.",
	"ssh":      "It is how other machines are reached.",
	"bash":     "It is the shell that commands are run with.",
	"go":       "This project's checks run with it.",
	"node":     "This project's checks run with it.",
	"npm":      "This project's checks run with it.",
	"cargo":    "This project's checks run with it.",
	"make":     "This project's checks run with it.",
	"xclip":    "It is how files and images are read from the clipboard.",
	"wl-paste": "It is how files and images are read from the clipboard.",
}

// needPrograms asks for what a coding session cannot do well without, before
// its first message is worked on.
func (h *Host) needPrograms(ctx context.Context) {
	if h.driver.typeName() != coding.Name {
		return
	}
	if err := h.getProgram(ctx, "git"); err != nil && ctx.Err() == nil {
		h.Notify(LevelWarning, "git: "+err.Error()+". The agent works without seeing what changed, and checks that compare changes are skipped.")
	}
}

// getProgram makes sure a program can be run, asking the user to install it
// when it is missing. It is a base.ProgramGetter.
func (h *Host) getProgram(ctx context.Context, name string) error {
	if programs.Locate(name) {
		return nil
	}
	program, known := programs.Find(filepath.Base(name))
	if !known {
		return fmt.Errorf("%s: %w", name, errProgramMissing)
	}
	h.programs.mu.Lock()
	defer h.programs.mu.Unlock()
	if err := h.programs.declined[program.Name]; err != nil {
		return err
	}
	if programs.Locate(name) { // while waiting for another question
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
	if !h.HasUI() || h.opts.NoInstalls {
		return byHand
	}
	command, can := program.Install(programs.Here())
	problem := ""
	for {
		title := program.Name + " is not installed. " + programUses[program.Name]
		if problem != "" {
			title = problem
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

// install runs an install command and says what went wrong, if anything did.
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

// runInstall runs the command the way its administrator rights are asked for:
// sudo through the executor, which asks for the password and keeps it from
// the models, everything else as it is, as the system asks.
func (h *Host) runInstall(ctx context.Context, command programs.Command) (code int, output string, err error) {
	if command.Elevation != programs.Sudo {
		result, err := base.RunCommand(ctx, "", command.Run(), h.opts.Env, installTimeout, 1<<20)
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
