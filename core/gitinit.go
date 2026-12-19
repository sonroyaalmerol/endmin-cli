package core

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets/scan"
)

// CmdGitInit is the slash command that makes a directory without Git a
// repository, with what /undo recorded of it as its history.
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

// requestGitInit answers /git-init beside the queue loop, as requestChange
// does /undo.
func (h *Host) requestGitInit() {
	h.spawn(func() {
		if !h.changes.asking.TryLock() {
			return
		}
		defer h.changes.asking.Unlock()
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
	workspace := h.recorded(ctx)
	if workspace == nil {
		return fmt.Errorf(notRecordedFmt, CmdGitInit)
	}
	if h.queue.Busy() || h.jobs.pending() != nil {
		h.Notify(LevelWarning, fmt.Sprintf(undoBusyFmt, CmdGitInit))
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
		history.Root, count(len(history.Commits), "commit"), listed(describeCommits(history.Commits)))
	options := []string{gitInitYes, gitInitNo}
	if len(private) > 0 {
		question += "\n\nThese files may hold secrets, which would stay in the history for good:\n" + listed(private)
		options = []string{gitInitWithout, gitInitWith, gitInitNo}
	}
	answer, ok := h.Select(ctx, question, options)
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
		text := fmt.Sprintf("%s is a Git repository now, with %s.", history.Root, count(len(made), "commit"))
		if len(leaveOut) > 0 {
			text += " " + count(len(leaveOut), "file") + " that may hold secrets stayed out; .gitignore names them."
		}
		h.Notify("success", text)
		h.addNote(fmt.Sprintf(gitInitNote, count(len(made), "commit")))
		return nil
	}})
	return nil
}

func describeCommits(commits []snapshots.Commit) []string {
	lines := make([]string, len(commits))
	for i, commit := range commits {
		lines[i] = fmt.Sprintf("  %s  %s (%s)", commit.At.Local().Format("2006-01-02 15:04"), commit.Subject, count(commit.Files, "file"))
	}
	// The latest say more about what the history is like.
	slices.Reverse(lines)
	return lines
}

const privateSeparator = " — "

// privateNames are files that hold secrets by what they are.
var privateNames = []string{".env", ".env.*", "*.env", "*.pem", "*.key", "*.p12", "*.pfx", "*.jks", "*.keystore", "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", ".netrc", ".npmrc", ".pypirc", "credentials", "credentials.json", "*.kubeconfig", "kubeconfig"}

// examples of such files are there to be shared.
var exampleNames = []string{"*.example", "*.sample", "*.template", "*.dist", "*.pub"}

// privateFiles are the files of history that may hold secrets, with why.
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
