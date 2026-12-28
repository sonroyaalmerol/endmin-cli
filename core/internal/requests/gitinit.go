// Package requests answers what a session asks of its user: a Git repository, a missing program and its secrets.
package requests

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/undo"
	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets/scan"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const CmdGitInit = "git-init"

const commitNoun = "commit"

const (
	gitInitYes      = "Make it a repository"
	gitInitWithout  = "Make it a repository, without those files"
	gitInitWith     = "Make it a repository, with those files as well"
	gitInitNo       = "Leave it as it is"
	GitInitAlready  = "This project is in a Git repository already."
	gitInitIdentity = "Git does not know whose commits these are. Run these two, with your own name and address, and then /" + CmdGitInit + " again:\n\n  git config --global user.name \"Your Name\"\n  git config --global user.email you@example.com"
	gitInitNote     = "[The user made the project a Git repository with /" + CmdGitInit + ": it has %s on the current branch, and Git tools work now.]\n\n"
	GitInitLarge    = "This folder is too large, or holds your home folder, so its files were not all recorded. Run git init yourself and choose what to add."
)

type Prompter interface {
	HasUI() bool
	Select(ctx context.Context, title string, options []string) (string, bool)
	Notify(level, message string)
}

type GitHost interface {
	Prompter
	Recorded(ctx context.Context) *snapshots.Workspace
	Busy() bool
	AskOpen(show func())
	Queue(do func(ctx context.Context) error)
	Note(text string)
}

func GitInit(ctx context.Context, host GitHost) error {
	workspace := host.Recorded(ctx)
	if workspace == nil {
		return fmt.Errorf(undo.NotRecordedFmt, CmdGitInit)
	}
	if host.Busy() {
		host.Notify(spec.LevelWarning, fmt.Sprintf(undo.BusyFmt, CmdGitInit))
		return nil
	}
	history, err := workspace.History(ctx)
	if err != nil {
		return err
	}
	if len(history.Commits) == 0 {
		host.Notify(spec.LevelInfo, "There are no files here yet. git init starts an empty repository.")
		return nil
	}
	private, err := privateFiles(ctx, history)
	if err != nil {
		return err
	}
	if !host.HasUI() {
		return errors.New("it needs someone to answer")
	}
	question := fmt.Sprintf("Make %s a Git repository? What was recorded of it becomes %s by you:\n\n%s",
		history.Root, undo.Count(len(history.Commits), commitNoun), undo.Listed(describeCommits(history.Commits)))
	options := []string{gitInitYes, gitInitNo}
	if len(private) > 0 {
		question += "\n\nThese files may hold secrets, which would stay in the history for good:\n" + undo.Listed(private)
		options = []string{gitInitWithout, gitInitWith, gitInitNo}
	}
	var answer string
	var ok bool
	host.AskOpen(func() { answer, ok = host.Select(ctx, question, options) })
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
	host.Queue(func(ctx context.Context) error {
		made, err := workspace.Adopt(ctx, history, leaveOut)
		if errors.Is(err, snapshots.ErrNoIdentity) {
			host.Notify(spec.LevelWarning, gitInitIdentity)
			return nil
		}
		if err != nil {
			return fmt.Errorf("/%s: %w; the folder is as it was", CmdGitInit, err)
		}
		text := fmt.Sprintf("%s is a Git repository now, with %s.", history.Root, undo.Count(len(made), commitNoun))
		if len(leaveOut) > 0 {
			text += " " + undo.Count(len(leaveOut), "file") + " that may hold secrets stayed out; .gitignore names them."
		}
		host.Notify("success", text)
		host.Note(fmt.Sprintf(gitInitNote, undo.Count(len(made), commitNoun)))
		return nil
	})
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
