// Package commit splits a finished run's changes into the commits its Execute
// handoff lists, and makes them.
package commit

import (
	"context"
	"fmt"
	"os"
	slashpath "path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/kept"
)

// A run that is done is committed by the harness, never by a model: exactly
// the files the run changed, in the commits its Execute handoff gives, each
// small enough to read at once and written like the repository's own.

const (
	BuiltLeftFmt = "\n\nThis pass left compiled programs in the project, which are not committed: %s. Delete them unless the user asked for them, and build outside of the project."
	Heading      = "Commits"

	// SettingKey turns committing finished runs off.
	SettingKey = "workflow.commit"

	// commitLines is the most changed lines a commit may have, so that a
	// person reads it at once; a single file that is larger goes alone.
	commitLines = workflow.CommitLines

	commitFormat         = "one line per commit under ## Commits, in the order to commit them: `- <message> | <file>, <file>`, with the message written like the repository's recent commits. An entry may be a directory (`internal/ui/`) or a glob (`internal/*/doc.go`) for every changed file under it; a file named outright goes in its own commit, and otherwise the narrowest entry takes it"
	commitMissingFmt     = "Not saved: a done Execute splits its changes into commits a person can read one at a time. Write %s. Files changed: %s"
	commitBadLineFmt     = "Not saved: %q under ## Commits is not `- <message> | <file>, <file>`."
	commitAttribution    = "Not saved: a commit message names no model, tool or co-author; it says only what changed: %q"
	commitStyleFmt       = "Not saved: the repository's commits start with a type and a colon, such as %q; write %q the same way."
	commitUnknownFmt     = "Not saved: under ## Commits, %s names no file this run changed. Files changed: %s"
	commitTwiceFmt       = "Not saved: %s is in more than one commit; each file goes in exactly one."
	commitLeftFmt        = "Not saved: every file the run changed goes in one commit; these are in none: %s"
	commitLargeFmt       = "The commit %q changes %d lines, more than a person reads at once (%d). It was accepted as it is; next time split such a change into commits that each make one change."
	builtNotCommittedFmt = "The run left compiled programs in the project, which are not committed: %s"
	committedFmt         = "Committed the run's changes: %s"
	unnamedFmt           = "Git does not know your name on this machine, so these commits carry the name %s. To have the next ones carry yours, run these two with your own name and address:\n\n  git config --global user.name \"Your Name\"\n  git config --global user.email you@example.com"
	commitFailedFmt      = "The run's changes were not all committed: %v"
)

var (
	conventional = regexp.MustCompile(`^[a-z]+(\([^)]+\))?!?: \S`)
	attribution  = regexp.MustCompile(`(?i)co-authored-by|signed-off-by|generated (with|by)|\x{1F916}|\b(by|with|via) (claude|gpt|gemini|deepseek|copilot|an? (ai|llm|model))\b`)
)

// Commit is one commit of a run: its message and its files.
type Commit struct {
	Message string
	Files   []string
}

// commitsOf reads the commits under ## Commits, or the line it cannot read.
func commitsOf(markdown string) ([]Commit, string) {
	var out []Commit
	for line := range strings.SplitSeq(kept.Section(markdown, Heading), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		item := strings.TrimLeft(line, "-*0123456789.) ")
		message, list, ok := strings.Cut(item, "|")
		message = strings.Trim(strings.TrimSpace(message), "`")
		if !ok || message == "" {
			return nil, line
		}
		var files []string
		for file := range strings.SplitSeq(list, ",") {
			if file = strings.Trim(strings.TrimSpace(file), "`"); file != "" {
				files = append(files, file)
			}
		}
		if len(files) == 0 {
			return nil, line
		}
		out = append(out, Commit{Message: message, Files: files})
	}
	return out, ""
}

type Committer struct {
	Host    specpkg.Host
	Store   workflow.Store
	Env     []string
	Setting func(string) string
	Kept    kept.Keeper
	Unslop  func(context.Context, []Commit) []Commit
}

// Problem says what keeps a done Execute handoff's commits from being
// made as they are, and what to do better next time without refusing them.
func (r Committer) Problem(ctx context.Context, marker specpkg.Marker, outcome workflow.Outcome, markdown string) (problem, note string) {
	if marker.Stage != workflow.StageExecute || outcome != workflow.OutcomeDone || !r.enabled() || !r.InRepository(ctx) {
		return "", ""
	}
	changed, err := r.OwnFiles(ctx, marker.ID)
	if err != nil || len(changed) == 0 {
		return "", ""
	}
	commits, bad := commitsOf(markdown)
	if bad != "" {
		return fmt.Sprintf(commitBadLineFmt, bad), ""
	}
	if len(commits) == 0 {
		return fmt.Sprintf(commitMissingFmt, commitFormat, strings.Join(changed, ", ")), ""
	}
	example, styled := r.conventionalStyle(ctx)
	for _, c := range commits {
		if attribution.MatchString(c.Message) {
			return fmt.Sprintf(commitAttribution, c.Message), ""
		}
		if styled && !conventional.MatchString(c.Message) {
			return fmt.Sprintf(commitStyleFmt, example, c.Message), ""
		}
	}
	placed, problem := Place(commits, changed)
	if problem != "" {
		return problem, ""
	}
	taken := map[string]bool{}
	sizes := r.changedLines(ctx, changed)
	var notes []string
	for _, c := range placed {
		lines := 0
		for _, file := range c.Files {
			taken[file] = true
			lines += sizes[file]
		}
		if lines > commitLines && len(c.Files) > 1 {
			notes = append(notes, fmt.Sprintf(commitLargeFmt, c.Message, lines, commitLines))
		}
	}
	var left []string
	for _, file := range changed {
		if !taken[file] {
			left = append(left, file)
		}
	}
	if len(left) > 0 {
		return fmt.Sprintf(commitLeftFmt, strings.Join(left, ", ")), ""
	}
	return "", strings.Join(notes, "\n")
}

// Place gives each changed file to one commit: the commit that names it
// outright, else the one whose directory or glob matches it most narrowly.
// The commits come back with their files spelled out.
func Place(commits []Commit, changed []string) ([]Commit, string) {
	owner := map[string]int{}
	type pattern struct {
		commit int
		entry  string
		hits   int
	}
	var patterns []*pattern
	for i, c := range commits {
		for _, entry := range c.Files {
			if !slices.Contains(changed, entry) {
				patterns = append(patterns, &pattern{commit: i, entry: entry})
				continue
			}
			if _, twice := owner[entry]; twice {
				return nil, fmt.Sprintf(commitTwiceFmt, entry)
			}
			owner[entry] = i
		}
	}
	for _, file := range changed {
		var best *pattern
		for _, p := range patterns {
			if !covers(p.entry, file) {
				continue
			}
			p.hits++
			if _, named := owner[file]; !named && (best == nil || len(p.entry) > len(best.entry)) {
				best = p
			}
		}
		if best != nil {
			owner[file] = best.commit
		}
	}
	var unknown []string
	for _, p := range patterns {
		if p.hits == 0 {
			unknown = append(unknown, p.entry)
		}
	}
	if len(unknown) > 0 {
		return nil, fmt.Sprintf(commitUnknownFmt, strings.Join(unknown, ", "), strings.Join(changed, ", "))
	}
	placed := make([]Commit, len(commits))
	for i, c := range commits {
		placed[i].Message = c.Message
	}
	for _, file := range changed {
		if i, ok := owner[file]; ok {
			placed[i].Files = append(placed[i].Files, file)
		}
	}
	return slices.DeleteFunc(placed, func(c Commit) bool { return len(c.Files) == 0 }), ""
}

// covers says whether a commit entry that is a directory or a glob takes file.
func covers(entry, file string) bool {
	if strings.ContainsAny(entry, "*?[") {
		if dir, ok := strings.CutSuffix(entry, "/**"); ok && !strings.ContainsAny(dir, "*?[") {
			return strings.HasPrefix(file, dir+"/")
		}
		matched, err := slashpath.Match(entry, file)
		return err == nil && matched
	}
	dir := strings.TrimSuffix(entry, "/")
	return dir != "" && strings.HasPrefix(file, dir+"/")
}

// refineMinLines is the smallest change a separate refinement pass is worth:
// below it, the automatic pass review covers it.
const refineMinLines = 60

// SmallChange says whether the run's change is too small to refine, and how
// many lines it changed. Without a baseline it cannot tell, and says no.
func (r Committer) SmallChange(ctx context.Context, run string) (int, bool) {
	if run == "" || r.Kept.Baseline(run) == nil {
		return 0, false
	}
	files, err := r.OwnFiles(ctx, run)
	if err != nil {
		return 0, false
	}
	total := 0
	for _, n := range r.changedLines(ctx, files) {
		total += n
	}
	return total, total < refineMinLines
}

// changedLines are the lines each file changed against the last commit; a
// new file counts all its lines.
func (r Committer) changedLines(ctx context.Context, files []string) map[string]int {
	sizes := map[string]int{}
	if stats, err := git.Open(r.Host.Cwd(), git.WithEnv(r.Env)).DiffStat(ctx, git.DiffOptions{From: "HEAD", Paths: files}); err == nil {
		for _, st := range stats {
			// A binary file counts as one line.
			sizes[st.Path] = max(st.Added+st.Deleted, 1)
		}
	}
	for _, file := range files {
		if _, ok := sizes[file]; ok {
			continue
		}
		if data, err := os.ReadFile(filepath.Join(r.Host.Cwd(), filepath.FromSlash(file))); err == nil {
			sizes[file] = strings.Count(string(data), "\n")
		}
	}
	return sizes
}

func (r Committer) enabled() bool {
	return r.Setting == nil || r.Setting(SettingKey) != "false"
}

func (r Committer) InRepository(ctx context.Context) bool {
	_, err := git.Open(r.Host.Cwd(), git.WithEnv(r.Env)).Toplevel(ctx)
	return err == nil
}

// conventionalStyle says whether most recent commits start with a type and a
// colon, with one of them.
func (r Committer) conventionalStyle(ctx context.Context) (string, bool) {
	commits, err := git.Open(r.Host.Cwd(), git.WithEnv(r.Env)).Log(ctx, "", 20)
	if err != nil || len(commits) == 0 {
		return "", false
	}
	matched, example := 0, ""
	for _, c := range commits {
		if subject := c.Subject; conventional.MatchString(subject) {
			matched++
			if example == "" {
				example = subject
			}
		}
	}
	return example, matched*2 > len(commits)
}

// RunFiles are the files the run changed: those that differ from the last
// commit and did not hold the same before the implementer first ran.
func (r Committer) RunFiles(ctx context.Context, run string) ([]string, error) {
	changed, err := r.Kept.ChangedFiles(ctx)
	if err != nil {
		return nil, err
	}
	before := r.Kept.Baseline(run)
	if before == nil {
		return nil, nil
	}
	var files []string
	for _, file := range changed {
		if print, ok := before[file]; ok && print == r.Kept.Fingerprint(file) {
			continue
		}
		files = append(files, file)
	}
	built := r.builtPrograms(ctx, files)
	return slices.DeleteFunc(files, func(file string) bool { return slices.Contains(built, file) }), nil
}

// builtPrograms are the files that are compiled programs Git does not track:
// what a build left, which belongs in no commit.
func (r Committer) builtPrograms(ctx context.Context, files []string) []string {
	var built []string
	for _, file := range files {
		if fileio.IsProgram(filepath.Join(r.Host.Cwd(), filepath.FromSlash(file))) {
			built = append(built, file)
		}
	}
	if len(built) == 0 {
		return nil
	}
	untracked, err := git.Open(r.Host.Cwd(), git.WithEnv(r.Env)).Untracked(ctx, built...)
	if err != nil {
		return nil
	}
	return slices.DeleteFunc(built, func(file string) bool { return !slices.Contains(untracked, file) })
}

// BuiltLeft tells of the programs a pass built within the project.
func (r Committer) BuiltLeft(ctx context.Context, changed []string) string {
	built := r.builtPrograms(ctx, changed)
	if len(built) == 0 {
		return ""
	}
	return fmt.Sprintf(BuiltLeftFmt, strings.Join(built, ", "))
}

// OwnFiles are the run's files that one of its passes changed, when it noted
// them: what another agent changed in the same tree meanwhile is not its own.
func (r Committer) OwnFiles(ctx context.Context, run string) ([]string, error) {
	files, err := r.RunFiles(ctx, run)
	touched := r.Kept.Touched(run)
	if err != nil || touched == nil {
		return files, err
	}
	return slices.DeleteFunc(files, func(file string) bool { return !touched[file] }), nil
}

// Run makes the commits a done run's Execute handoff gives, in order,
// and says how it went.
func (r Committer) Run(ctx context.Context, marker specpkg.Marker) {
	if !r.enabled() || !r.InRepository(ctx) {
		return
	}
	_, markdown, err := r.Store.ReadHandoff(marker.ID, workflow.StageExecute)
	if err != nil {
		return
	}
	commits, _ := commitsOf(markdown)
	if changed, err := r.OwnFiles(ctx, marker.ID); err == nil {
		if placed, problem := Place(commits, changed); problem == "" {
			commits = placed
		}
	}
	commits = r.Unslop(ctx, commits)
	g := git.Open(r.Host.Cwd(), git.WithEnv(r.Env))
	var made []string
	for _, c := range commits {
		hash, err := g.Commit(ctx, c.Message, c.Files...)
		if err != nil {
			r.Host.Notify(specpkg.LevelWarning, fmt.Sprintf(commitFailedFmt, err))
			return
		}
		made = append(made, hash[:min(len(hash), 7)]+" "+c.Message)
	}
	if changed, err := r.Kept.ChangedFiles(ctx); err == nil {
		touched := r.Kept.Touched(marker.ID)
		built := slices.DeleteFunc(r.builtPrograms(ctx, changed), func(file string) bool { return !touched[file] })
		if len(built) > 0 {
			r.Host.Notify(specpkg.LevelInfo, fmt.Sprintf(builtNotCommittedFmt, strings.Join(built, ", ")))
		}
	}
	if len(made) > 0 {
		r.Host.Notify(specpkg.LevelInfo, fmt.Sprintf(committedFmt, strings.Join(made, "; ")))
		if !g.Named(ctx) {
			r.Host.Notify(specpkg.LevelWarning, fmt.Sprintf(unnamedFmt, git.UnnamedAuthor))
		}
	}
}

func Attributed(message string) bool { return attribution.MatchString(message) }
