// Package backups is the backup tool of ops: backups of files on this
// machine or on ssh hosts, kept in restic repositories here or on another
// host, and restored anywhere. Every change is put to the user first, at its
// risk, and the repository's password is never seen by a model.
package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/pkg/sftp"

	"github.com/sonroyaalmerol/endmin-cli/internal/backup"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// Name is the tool's name.
const Name = "backup"

// Setting is the setting that names the repository used when a call names
// none.
const Setting = "backup.repository"

const (
	passwordTries = 3
	listLimit     = 200

	optionYes = "Yes, go ahead"
	optionNo  = "No"
)

// Deps are what the tool needs.
type Deps struct {
	Exec     *remote.Executor
	Vault    secrets.Vault
	Approver remote.Approver
	// Repository is the setting's value, read at every call; empty for the
	// default.
	Repository func() string
	// Default is the repository when none is set.
	Default string
}

type params struct {
	Action     string   `json:"action"`
	Repository string   `json:"repository,omitempty"`
	Target     string   `json:"target,omitempty"`
	Paths      []string `json:"paths,omitempty"`
	Exclude    []string `json:"exclude,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Snapshot   string   `json:"snapshot,omitempty"`
	Host       string   `json:"host,omitempty"`
	Path       string   `json:"path,omitempty"`
	Into       string   `json:"into,omitempty"`
	Overwrite  bool     `json:"overwrite,omitempty"`
	ReadData   bool     `json:"readData,omitempty"`
}

// Tool is the backup tool.
func Tool(deps Deps) toolkit.Tool {
	t := &tool{deps: deps}
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name:  Name,
			Label: "Back up and restore files",
			Description: "Back up files of a target, this machine or an ssh host, into a restic repository, and restore them to any target. " +
				"The repository is the configured one unless repository names another: a folder here, or sftp:HOST:/folder on an ssh host, as restic writes it; restic itself can read and write it too. " +
				"Actions: init makes the repository; backup saves paths of target as a snapshot, reading again only what changed; snapshots lists them; ls shows what a snapshot holds below path; " +
				"restore writes a snapshot, or only path of it, under the folder into on target, and never over existing files unless overwrite; check looks for damage, and with readData reads all data. " +
				"The user is asked before init, backup and restore, and types the repository's password themselves. A backup over ssh reads only what the ssh user may read.",
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["action"],"properties":{` +
				`"action":{"type":"string","enum":["init","backup","snapshots","ls","restore","check"]},` +
				`"repository":{"type":"string","description":"A folder on this machine, or sftp:HOST:/folder; default the configured repository"},` +
				`"target":{"type":"string","description":"\"local\" or an ssh host: what is backed up, or where a restore writes. Default local."},` +
				`"paths":{"type":"array","items":{"type":"string"},"description":"backup: absolute paths on target"},` +
				`"exclude":{"type":"array","items":{"type":"string"},"description":"backup: names or paths to leave out, with * and ?"},` +
				`"tags":{"type":"array","items":{"type":"string"}},` +
				`"snapshot":{"type":"string","description":"ls, restore: an ID, its beginning, or latest (default)"},` +
				`"host":{"type":"string","description":"snapshots, ls, restore: only snapshots of this host"},` +
				`"path":{"type":"string","description":"ls: the folder to show; restore: only this file or folder"},` +
				`"into":{"type":"string","description":"restore: the folder on target that the snapshot's paths go under"},` +
				`"overwrite":{"type":"boolean","description":"restore: replace files that are there"},` +
				`"readData":{"type":"boolean","description":"check: read and verify all data, which takes long"}}}`),
		},
		Run: t.run,
	}
}

type tool struct{ deps Deps }

// place is a folder on a file system, and how it is named.
type place struct {
	fs     backup.FS
	root   string
	name   string
	remote bool
	close  func() error
}

var (
	sftpForm   = regexp.MustCompile(`^sftp:([^:/]+):(.+)$`)
	notInNames = regexp.MustCompile(`[^A-Za-z0-9]+`)
)

func (t *tool) run(ctx context.Context, raw json.RawMessage, update adapter.Update) (_ adapter.ToolResult, err error) {
	var p params
	if err = json.Unmarshal(raw, &p); err != nil {
		return toolkit.Fail("the arguments are not valid: %v", err), nil
	}
	repoName := strings.TrimSpace(p.Repository)
	if repoName == "" && t.deps.Repository != nil {
		repoName = strings.TrimSpace(t.deps.Repository())
	}
	if repoName == "" {
		repoName = t.deps.Default
	}
	repoPlace, err := t.open(ctx, repoName)
	if err != nil {
		return toolkit.Fail("%v", err), nil
	}
	defer closing(&err, repoPlace.close)
	result, err := t.act(ctx, p, repoPlace, update)
	if err != nil {
		if ctx.Err() != nil {
			return adapter.ToolResult{}, ctx.Err()
		}
		return toolkit.Fail("%s: %v", p.Action, err), nil
	}
	return result, nil
}

// open reaches a repository's folder.
func (t *tool) open(ctx context.Context, name string) (place, error) {
	if match := sftpForm.FindStringSubmatch(name); match != nil {
		target, err := remote.ParseTarget(match[1])
		if err != nil {
			return place{}, err
		}
		fsys, closer, err := t.connect(ctx, target)
		if err != nil {
			return place{}, err
		}
		return place{fs: fsys, root: match[2], name: name, remote: true, close: closer}, nil
	}
	if strings.HasPrefix(name, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return place{}, err
		}
		name = filepath.Join(home, strings.TrimPrefix(name, "~"))
	}
	if !filepath.IsAbs(name) {
		return place{}, fmt.Errorf("the repository %q is neither an absolute folder nor sftp:HOST:/folder", name)
	}
	return place{fs: &backup.Local{}, root: filepath.ToSlash(name), name: name, close: func() error { return nil }}, nil
}

// connect opens SFTP to a host over the executor's ssh.
func (t *tool) connect(ctx context.Context, target remote.Target) (backup.FS, func() error, error) {
	if t.deps.Exec == nil {
		return nil, nil, errors.New("this session cannot reach other hosts")
	}
	stream, err := t.deps.Exec.Subsystem(ctx, target, "sftp")
	if err != nil {
		return nil, nil, err
	}
	client, err := sftp.NewClientPipe(stream.Out, stream.In)
	if err != nil {
		return nil, nil, errors.Join(fmt.Errorf("%s offers no SFTP: %w", target, err), stream.Close())
	}
	return &backup.SFTP{Client: client, Name: target.Host}, func() error { return errors.Join(client.Close(), stream.Close()) }, nil
}

// on reaches the files of a target.
func (t *tool) on(ctx context.Context, name string) (place, error) {
	target, err := remote.ParseTarget(name)
	if err != nil {
		return place{}, err
	}
	if target.Host == "" {
		return place{fs: &backup.Local{}, name: "this machine", close: func() error { return nil }}, nil
	}
	fsys, closer, err := t.connect(ctx, target)
	if err != nil {
		return place{}, err
	}
	return place{fs: fsys, name: target.Host, remote: true, close: closer}, nil
}

// ask puts a change to the user.
func (t *tool) ask(ctx context.Context, level risk.Level, question string) error {
	if t.deps.Approver == nil || !t.deps.Approver.HasUI() {
		return errors.New("this needs a person to approve it, and this session has none")
	}
	answer, ok := t.deps.Approver.Select(risk.With(ctx, level), question, []string{optionYes, optionNo})
	if !ok || answer != optionYes {
		return errors.New("the user did not approve it; nothing was done. Ask what they want instead")
	}
	return nil
}

// secretName is the name in the vault of a repository's password.
func secretName(repo string) string {
	return "backup_password_" + strings.Trim(notInNames.ReplaceAllString(repo, "_"), "_")
}

// unlock opens a repository with the password the user types.
func (t *tool) unlock(ctx context.Context, at place) (*backup.Repository, error) {
	if exists, err := backup.Exists(at.fs, at.root); err != nil || !exists {
		if err == nil {
			err = fmt.Errorf("%s holds no repository yet; init makes one", at.name)
		}
		return nil, err
	}
	name := secretName(at.name)
	purpose := "the password of the backup repository " + at.name
	for try := range passwordTries {
		if try > 0 {
			t.deps.Vault.Forget(name)
			purpose = "that was not accepted; " + strings.TrimPrefix(purpose, "that was not accepted; ")
		}
		if err := t.deps.Vault.Ask(ctx, name, purpose); err != nil {
			return nil, fmt.Errorf("no password was given (%w); tell the user instead of retrying", err)
		}
		password, _ := t.deps.Vault.Value(name)
		repo, err := backup.Open(ctx, at.fs, at.root, password)
		if !errors.Is(err, backup.ErrPassword) {
			return repo, err
		}
	}
	t.deps.Vault.Forget(name)
	return nil, fmt.Errorf("the password was wrong %d times; tell the user instead of retrying", passwordTries)
}

func (t *tool) act(ctx context.Context, p params, at place, update adapter.Update) (_ adapter.ToolResult, err error) {
	if p.Action == "init" {
		return t.init(ctx, at)
	}
	repo, err := t.unlock(ctx, at)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	defer closing(&err, repo.Close)
	switch p.Action {
	case "backup":
		return t.backup(ctx, p, at, repo, update)
	case "snapshots":
		return t.snapshots(ctx, p, repo)
	case "ls":
		return t.ls(ctx, p, repo)
	case "restore":
		return t.restore(ctx, p, at, repo, update)
	case "check":
		problems, err := repo.Check(ctx, p.ReadData)
		if err != nil {
			return adapter.ToolResult{}, err
		}
		if len(problems) == 0 {
			return toolkit.Text("No problems found in " + at.name + "."), nil
		}
		return toolkit.Fail("%d problems:\n- %s", len(problems), strings.Join(problems, "\n- ")), nil
	}
	return toolkit.Fail("%q is not an action", p.Action), nil
}

func (t *tool) init(ctx context.Context, at place) (_ adapter.ToolResult, err error) {
	if exists, err := backup.Exists(at.fs, at.root); err != nil || exists {
		if err == nil {
			return toolkit.Text(at.name + " holds a repository already; use it."), nil
		}
		return adapter.ToolResult{}, err
	}
	level := risk.Medium
	if at.remote {
		level = risk.High
	}
	if err := t.ask(ctx, level, "Make a backup repository at "+at.name+"? You will type its password next; without that password the backups cannot be read by anyone."); err != nil {
		return adapter.ToolResult{}, err
	}
	name := secretName(at.name)
	t.deps.Vault.Forget(name)
	if err := t.deps.Vault.Ask(ctx, name, "a new password for the backup repository "+at.name+"; keep it somewhere safe"); err != nil {
		return adapter.ToolResult{}, fmt.Errorf("no password was given (%w)", err)
	}
	password, _ := t.deps.Vault.Value(name)
	repo, err := backup.Init(ctx, at.fs, at.root, password)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	defer closing(&err, repo.Close)
	return toolkit.Text(fmt.Sprintf("Made the repository %s (id %s).", at.name, repo.ID()[:8])), nil
}

func (t *tool) backup(ctx context.Context, p params, at place, repo *backup.Repository, update adapter.Update) (_ adapter.ToolResult, err error) {
	src, err := t.on(ctx, p.Target)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	defer closing(&err, src.close)
	level := risk.Medium
	if at.remote {
		level = risk.High
	}
	question := fmt.Sprintf("Back up %s of %s into %s?", strings.Join(p.Paths, ", "), src.name, at.name)
	if len(p.Exclude) > 0 {
		question += " Leaving out " + strings.Join(p.Exclude, ", ") + "."
	}
	if err := t.ask(ctx, level, question); err != nil {
		return adapter.ToolResult{}, err
	}
	started := time.Now()
	result, err := repo.Backup(ctx, src.fs, backup.Options{Paths: p.Paths, Excludes: p.Exclude, Tags: p.Tags, Progress: progress(update)})
	if err != nil {
		return adapter.ToolResult{}, err
	}
	s := result.Snapshot.Summary
	var b base.TextBuffer
	b.Addf("Snapshot %s of %s in %s, in %s: %d files, %s; %d new, %d changed, %d unchanged; %s of new data.",
		result.Snapshot.ID.Short(), src.name, at.name, time.Since(started).Round(time.Second), s.TotalFiles, backup.Size(s.TotalBytes), s.FilesNew, s.FilesChanged, s.FilesUnmodified, backup.Size(s.DataAdded))
	if len(result.Skipped) > 0 {
		b.Addf("\n%d could not be read and are not in it:\n- %s", len(result.Skipped), strings.Join(result.Skipped, "\n- "))
	}
	return toolkit.Text(b.String()), nil
}

func (t *tool) snapshots(ctx context.Context, p params, repo *backup.Repository) (adapter.ToolResult, error) {
	all, err := repo.Snapshots(ctx)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	var lines []string
	for _, s := range all {
		if p.Host == "" || s.Hostname == p.Host {
			lines = append(lines, s.String())
		}
	}
	if len(lines) == 0 {
		return toolkit.Text("No snapshots."), nil
	}
	return toolkit.Text(strings.Join(lines[max(0, len(lines)-listLimit):], "\n")), nil
}

func (t *tool) find(ctx context.Context, p params, repo *backup.Repository) (backup.Snapshot, error) {
	name := strings.TrimSpace(p.Snapshot)
	if name == "" {
		name = "latest"
	}
	return repo.FindSnapshot(ctx, name, p.Host)
}

func (t *tool) ls(ctx context.Context, p params, repo *backup.Repository) (adapter.ToolResult, error) {
	snap, err := t.find(ctx, p, repo)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	entries, more, err := repo.List(ctx, snap, p.Path, listLimit)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	var b base.TextBuffer
	b.Addf("%s\n", snap)
	for _, e := range entries {
		b.Addf("%s %10s %s %s\n", e.Node.Mode, backup.Size(e.Node.Size), e.Node.ModTime.Local().Format("2006-01-02 15:04"), e.Path)
	}
	if more {
		b.Addf("[more than %d; name a deeper path]\n", listLimit)
	}
	return toolkit.Text(strings.TrimRight(b.String(), "\n")), nil
}

func (t *tool) restore(ctx context.Context, p params, at place, repo *backup.Repository, update adapter.Update) (_ adapter.ToolResult, err error) {
	if strings.TrimSpace(p.Into) == "" {
		return toolkit.Fail("name the folder to restore into, such as /tmp/restore; the snapshot's paths go below it"), nil
	}
	snap, err := t.find(ctx, p, repo)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	dst, err := t.on(ctx, p.Target)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	defer closing(&err, dst.close)
	what := "all of snapshot " + snap.ID.Short()
	if p.Path != "" {
		what = p.Path + " from snapshot " + snap.ID.Short()
	}
	level, question := risk.High, fmt.Sprintf("Restore %s (%s, %s) into %s on %s? Files that are there stop it, and nothing is written.", what, snap.Time.Local().Format("2006-01-02 15:04"), snap.Hostname, p.Into, dst.name)
	if p.Overwrite {
		level, question = risk.Extreme, fmt.Sprintf("Restore %s (%s, %s) into %s on %s, replacing the files that are there? What they hold now is lost.", what, snap.Time.Local().Format("2006-01-02 15:04"), snap.Hostname, p.Into, dst.name)
	}
	if err := t.ask(ctx, level, question); err != nil {
		return adapter.ToolResult{}, err
	}
	done, err := repo.Restore(ctx, snap, dst.fs, backup.RestoreOptions{Target: path.Clean(p.Into), Include: p.Path, Overwrite: p.Overwrite, Progress: progress(update)})
	if err != nil {
		return adapter.ToolResult{}, err
	}
	var b base.TextBuffer
	b.Addf("Restored %d files, %d folders and %d links, %s, into %s on %s.", done.Files, done.Dirs, done.Links, backup.Size(done.Bytes), p.Into, dst.name)
	if len(done.Problems) > 0 {
		b.Addf("\nSome owners, modes or times could not be set:\n- %s", strings.Join(done.Problems[:min(5, len(done.Problems))], "\n- "))
	}
	return toolkit.Text(b.String()), nil
}

// closing adds what closing something says to err.
func closing(err *error, close func() error) {
	*err = errors.Join(*err, close())
}

func progress(update adapter.Update) func(string) {
	if update == nil {
		return nil
	}
	return func(text string) { update(text) }
}
