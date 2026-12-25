// Package backups keeps the files that ops changes, on this machine or on
// ssh hosts, before it changes them, so that a change that goes wrong can be
// put back. The backups are restic repositories. The model sees and restores
// them with the backup tool; a restore is put to the user first.
package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/backup"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// Name is the tool's name.
const Name = "backup"

const (
	listLimit = 200

	optionYes = "Yes, go ahead"
	optionNo  = "No"
)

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
	ReadData   bool     `json:"readData,omitempty"`
}

var description = prompt.New("tools/backups/description", "The harness keeps the files a change through {{tool \"ops_exec\"}} touches before it runs, and offers them back if the change fails. Use this tool to back up more on your own before a risky change, to see what was kept, and to restore it. "+
	"target is this machine or an ssh host. Actions: backup keeps paths of target; snapshots lists what was kept; ls shows what a snapshot holds below path; "+
	"restore writes a snapshot, or only path of it, back where it was, or under the folder into, on target; check looks for damage, and with readData reads all data. "+
	"restore asks the user first. Linux, BSD, macOS and Windows targets are all served; on Windows, paths are such as C:/ProgramData/app.")

func init() {
	prompt.Tools(guard.OpsExec)
}

var toolSpec = adapter.Register(adapter.ToolSpec{
	Name:        Name,
	Label:       "Keep and restore files",
	Description: description.Text(),
	Deferred:    true,
	Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["action"],"properties":{` +
		`"action":{"type":"string","enum":["backup","snapshots","ls","restore","check"]},` +
		`"repository":{"type":"string","description":"A folder on this machine, or sftp:HOST:/folder; default the configured repository"},` +
		`"target":{"type":"string","description":"\"local\" or an ssh host: what is backed up, or where a restore writes. Default local."},` +
		`"paths":{"type":"array","items":{"type":"string"},"description":"backup: absolute paths on target"},` +
		`"exclude":{"type":"array","items":{"type":"string"},"description":"backup: names or paths to leave out, with * and ?"},` +
		`"tags":{"type":"array","items":{"type":"string"}},` +
		`"snapshot":{"type":"string","description":"ls, restore: an ID, its beginning, or latest (default)"},` +
		`"host":{"type":"string","description":"snapshots, ls, restore: only snapshots of this host"},` +
		`"path":{"type":"string","description":"ls: the folder to show; restore: only this file or folder"},` +
		`"into":{"type":"string","description":"restore: a folder on target to put the files under instead of where they were"},` +
		`"readData":{"type":"boolean","description":"check: read and verify all data, which takes long"}}}`),
})

func Tool(keeper *Keeper) toolkit.Tool {
	t := &tool{keeper: keeper}
	return toolkit.Tool{Spec: toolSpec, Run: t.run}
}

type tool struct{ keeper *Keeper }

func (t *tool) run(ctx context.Context, raw json.RawMessage, update adapter.Update) (_ adapter.ToolResult, err error) {
	var p params
	if err = json.Unmarshal(raw, &p); err != nil {
		return toolkit.Fail("the arguments are not valid: %v", err), nil
	}
	at, repo, err := t.keeper.repository(ctx, p.Repository)
	if err != nil {
		if ctx.Err() != nil {
			return adapter.ToolResult{}, ctx.Err()
		}
		return toolkit.Fail("%v", err), nil
	}
	defer closing(&err, at.close)
	defer closing(&err, repo.Close)
	result, err := t.act(ctx, p, at, repo, update)
	if err != nil {
		if ctx.Err() != nil {
			return adapter.ToolResult{}, ctx.Err()
		}
		return toolkit.Fail("%s: %v", p.Action, err), nil
	}
	return result, nil
}

// ask puts a change to the user.
func (t *tool) ask(ctx context.Context, level risk.Level, question string) error {
	approver := t.keeper.deps.Approver
	if approver == nil || !approver.HasUI() {
		return errors.New("this needs a person to approve it, and this session has none")
	}
	if verdict := risk.Ask(ctx, approver, level, question, optionYes, optionNo); verdict != risk.Approved {
		return errors.New(verdict.Told("the user did not approve it; nothing was done. Ask what they want instead"))
	}
	return nil
}

func (t *tool) act(ctx context.Context, p params, at place, repo *backup.Repository, update adapter.Update) (adapter.ToolResult, error) {
	switch p.Action {
	case "backup":
		return t.backup(ctx, p, at, repo, update)
	case "snapshots":
		return t.snapshots(ctx, p, repo)
	case "ls":
		return t.ls(ctx, p, repo)
	case "restore":
		return t.restore(ctx, p, repo, update)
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

func (t *tool) backup(ctx context.Context, p params, at place, repo *backup.Repository, update adapter.Update) (_ adapter.ToolResult, err error) {
	target, err := remote.ParseTarget(p.Target)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	src, err := t.keeper.files(ctx, target, false)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	defer closing(&err, src.close)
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

func (t *tool) restore(ctx context.Context, p params, repo *backup.Repository, update adapter.Update) (_ adapter.ToolResult, err error) {
	snap, err := t.find(ctx, p, repo)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	target, err := remote.ParseTarget(p.Target)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	what := "all of snapshot " + snap.ID.Short()
	if p.Path != "" {
		what = p.Path + " from snapshot " + snap.ID.Short()
	}
	when := snap.Time.Local().Format("2006-01-02 15:04")
	into, inPlace := path.Clean(strings.ReplaceAll(p.Into, `\`, "/")), strings.TrimSpace(p.Into) == ""
	question := fmt.Sprintf("Restore %s (%s, %s) into %s on %s? Files that are there stop it, and nothing is written.", what, when, snap.Hostname, into, target)
	if inPlace {
		into = "where it was"
		question = fmt.Sprintf("Put back %s (%s, %s) where it was on %s, replacing what is there now?", what, when, snap.Hostname, target)
	}
	if err := t.ask(ctx, risk.High, question); err != nil {
		return adapter.ToolResult{}, err
	}
	// In place, files are mostly root's, and as root their owners come back
	// as well.
	dst, err := t.keeper.files(ctx, target, inPlace)
	if err != nil && inPlace {
		dst, err = t.keeper.files(ctx, target, false)
	}
	if err != nil {
		return adapter.ToolResult{}, err
	}
	defer closing(&err, dst.close)
	done, err := repo.Restore(ctx, snap, dst.fs, backup.RestoreOptions{Target: into, InPlace: inPlace, Include: p.Path, Overwrite: inPlace, Progress: progress(update)})
	if err != nil {
		return adapter.ToolResult{}, err
	}
	var b base.TextBuffer
	b.Addf("Restored %d files, %d folders and %d links, %s, into %s on %s.", done.Files, done.Dirs, done.Links, backup.Size(done.Bytes), into, target)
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
