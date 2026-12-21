package coding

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
)

// A run that is done is committed by the harness, never by a model: exactly
// the files the run changed, in the commits its Execute handoff gives, each
// small enough to read at once and written like the repository's own.

const (
	// CommitSetting turns committing finished runs off.
	CommitSetting = "workflow.commit"

	// commitLines is the most changed lines a commit may have, so that a
	// person reads it at once; a single file that is larger goes alone.
	commitLines = workflow.CommitLines

	commitHeading        = "Commits"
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

// commit is one commit of a run: its message and its files.
type commit struct {
	message string
	files   []string
}

// commitsOf reads the commits under ## Commits, or the line it cannot read.
func commitsOf(markdown string) ([]commit, string) {
	var out []commit
	for line := range strings.SplitSeq(section(markdown, commitHeading), "\n") {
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
		out = append(out, commit{message: message, files: files})
	}
	return out, ""
}

// commitProblem says what keeps a done Execute handoff's commits from being
// made as they are, and what to do better next time without refusing them.
func (e *Engine) commitProblem(ctx context.Context, marker specpkg.Marker, outcome workflow.Outcome, markdown string) (problem, note string) {
	if marker.Stage != workflow.StageExecute || outcome != workflow.OutcomeDone || !e.commits() || !e.inRepository(ctx) {
		return "", ""
	}
	changed, err := e.ownFiles(ctx, marker.ID)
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
	example, styled := e.conventionalStyle(ctx)
	for _, c := range commits {
		if attribution.MatchString(c.message) {
			return fmt.Sprintf(commitAttribution, c.message), ""
		}
		if styled && !conventional.MatchString(c.message) {
			return fmt.Sprintf(commitStyleFmt, example, c.message), ""
		}
	}
	placed, problem := placeCommits(commits, changed)
	if problem != "" {
		return problem, ""
	}
	taken := map[string]bool{}
	sizes := e.changedLines(ctx, changed)
	var notes []string
	for _, c := range placed {
		lines := 0
		for _, file := range c.files {
			taken[file] = true
			lines += sizes[file]
		}
		if lines > commitLines && len(c.files) > 1 {
			notes = append(notes, fmt.Sprintf(commitLargeFmt, c.message, lines, commitLines))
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

// placeCommits gives each changed file to one commit: the commit that names it
// outright, else the one whose directory or glob matches it most narrowly.
// The commits come back with their files spelled out.
func placeCommits(commits []commit, changed []string) ([]commit, string) {
	owner := map[string]int{}
	type pattern struct {
		commit int
		entry  string
		hits   int
	}
	var patterns []*pattern
	for i, c := range commits {
		for _, entry := range c.files {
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
	placed := make([]commit, len(commits))
	for i, c := range commits {
		placed[i].message = c.message
	}
	for _, file := range changed {
		if i, ok := owner[file]; ok {
			placed[i].files = append(placed[i].files, file)
		}
	}
	return slices.DeleteFunc(placed, func(c commit) bool { return len(c.files) == 0 }), ""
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

// changedLines are the lines each file changed against the last commit; a
// new file counts all its lines.
// refineMinLines is the smallest change a separate refinement pass is worth:
// below it, the automatic pass review covers it.
const refineMinLines = 60

// smallChange says whether the run's change is too small to refine, and how
// many lines it changed. Without a baseline it cannot tell, and says no.
func (e *Engine) smallChange(ctx context.Context, run string) (int, bool) {
	if run == "" || e.baseline(run) == nil {
		return 0, false
	}
	files, err := e.ownFiles(ctx, run)
	if err != nil {
		return 0, false
	}
	total := 0
	for _, n := range e.changedLines(ctx, files) {
		total += n
	}
	return total, total < refineMinLines
}

func (e *Engine) changedLines(ctx context.Context, files []string) map[string]int {
	sizes := map[string]int{}
	if stats, err := git.Open(e.host.Cwd(), git.WithEnv(e.cfg.Env)).DiffStat(ctx, git.DiffOptions{From: "HEAD", Paths: files}); err == nil {
		for _, st := range stats {
			// A binary file counts as one line.
			sizes[st.Path] = max(st.Added+st.Deleted, 1)
		}
	}
	for _, file := range files {
		if _, ok := sizes[file]; ok {
			continue
		}
		if data, err := os.ReadFile(filepath.Join(e.host.Cwd(), filepath.FromSlash(file))); err == nil {
			sizes[file] = strings.Count(string(data), "\n")
		}
	}
	return sizes
}

func (e *Engine) commits() bool {
	return e.cfg.Setting == nil || e.cfg.Setting(CommitSetting) != "false"
}

func (e *Engine) inRepository(ctx context.Context) bool {
	_, err := git.Open(e.host.Cwd(), git.WithEnv(e.cfg.Env)).Toplevel(ctx)
	return err == nil
}

// conventionalStyle says whether most recent commits start with a type and a
// colon, with one of them.
func (e *Engine) conventionalStyle(ctx context.Context) (string, bool) {
	commits, err := git.Open(e.host.Cwd(), git.WithEnv(e.cfg.Env)).Log(ctx, "", 20)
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

// runFiles are the files the run changed: those that differ from the last
// commit and did not hold the same before the implementer first ran.
func (e *Engine) runFiles(ctx context.Context, run string) ([]string, error) {
	changed, err := e.changedFiles(ctx)
	if err != nil {
		return nil, err
	}
	before := e.baseline(run)
	if before == nil {
		return nil, nil
	}
	var files []string
	for _, file := range changed {
		if print, ok := before[file]; ok && print == e.fingerprint(file) {
			continue
		}
		files = append(files, file)
	}
	built := e.builtPrograms(ctx, files)
	return slices.DeleteFunc(files, func(file string) bool { return slices.Contains(built, file) }), nil
}

// builtPrograms are the files that are compiled programs Git does not track:
// what a build left, which belongs in no commit.
func (e *Engine) builtPrograms(ctx context.Context, files []string) []string {
	var built []string
	for _, file := range files {
		if fileio.IsProgram(filepath.Join(e.host.Cwd(), filepath.FromSlash(file))) {
			built = append(built, file)
		}
	}
	if len(built) == 0 {
		return nil
	}
	untracked, err := git.Open(e.host.Cwd(), git.WithEnv(e.cfg.Env)).Untracked(ctx, built...)
	if err != nil {
		return nil
	}
	return slices.DeleteFunc(built, func(file string) bool { return !slices.Contains(untracked, file) })
}

// builtLeft tells of the programs a pass built within the project.
func (e *Engine) builtLeft(ctx context.Context, changed []string) string {
	built := e.builtPrograms(ctx, changed)
	if len(built) == 0 {
		return ""
	}
	return fmt.Sprintf(BuiltLeftFmt, strings.Join(built, ", "))
}

// ownFiles are the run's files that one of its passes changed, when it noted
// them: what another agent changed in the same tree meanwhile is not its own.
func (e *Engine) ownFiles(ctx context.Context, run string) ([]string, error) {
	files, err := e.runFiles(ctx, run)
	touched := e.touched(run)
	if err != nil || touched == nil {
		return files, err
	}
	return slices.DeleteFunc(files, func(file string) bool { return !touched[file] }), nil
}

// commitRun makes the commits a done run's Execute handoff gives, in order,
// and says how it went.
func (e *Engine) commitRun(ctx context.Context, marker specpkg.Marker) {
	if !e.commits() || !e.inRepository(ctx) {
		return
	}
	_, markdown, err := e.store.ReadHandoff(marker.ID, workflow.StageExecute)
	if err != nil {
		return
	}
	commits, _ := commitsOf(markdown)
	if changed, err := e.ownFiles(ctx, marker.ID); err == nil {
		if placed, problem := placeCommits(commits, changed); problem == "" {
			commits = placed
		}
	}
	commits = e.unslop(ctx, commits)
	g := git.Open(e.host.Cwd(), git.WithEnv(e.cfg.Env))
	var made []string
	for _, c := range commits {
		hash, err := g.Commit(ctx, c.message, c.files...)
		if err != nil {
			e.host.Notify(specpkg.LevelWarning, fmt.Sprintf(commitFailedFmt, err))
			return
		}
		made = append(made, hash[:min(len(hash), 7)]+" "+c.message)
	}
	if changed, err := e.changedFiles(ctx); err == nil {
		touched := e.touched(marker.ID)
		built := slices.DeleteFunc(e.builtPrograms(ctx, changed), func(file string) bool { return !touched[file] })
		if len(built) > 0 {
			e.host.Notify(specpkg.LevelInfo, fmt.Sprintf(builtNotCommittedFmt, strings.Join(built, ", ")))
		}
	}
	if len(made) > 0 {
		e.host.Notify(specpkg.LevelInfo, fmt.Sprintf(committedFmt, strings.Join(made, "; ")))
		if !g.Named(ctx) {
			e.host.Notify(specpkg.LevelWarning, fmt.Sprintf(unnamedFmt, git.UnnamedAuthor))
		}
	}
}
