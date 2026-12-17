package coding

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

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
	commitLines = 400

	commitHeading     = "Commits"
	commitFormat      = "one line per commit under ## Commits, in the order to commit them: `- <message> | <file>, <file>`, with the message written like the repository's recent commits"
	commitMissingFmt  = "Not saved: a done Execute splits its changes into commits a person can read one at a time. Write %s. Files changed: %s"
	commitBadLineFmt  = "Not saved: %q under ## Commits is not `- <message> | <file>, <file>`."
	commitAttribution = "Not saved: a commit message names no model, tool or co-author; it says only what changed: %q"
	commitStyleFmt    = "Not saved: the repository's commits start with a type and a colon, such as %q; write %q the same way."
	commitUnknownFmt  = "Not saved: %s under ## Commits did not change in this run."
	commitTwiceFmt    = "Not saved: %s is in more than one commit; each file goes in exactly one."
	commitLeftFmt     = "Not saved: every file the run changed goes in one commit; these are in none: %s"
	commitLargeFmt    = "Not saved: the commit %q changes %d lines, more than a person reads at once (%d). Split it into smaller commits that each make one change; a file larger than that goes alone."
	committedFmt      = "Committed the run's changes: %s"
	commitFailedFmt   = "The run's changes were not all committed: %v"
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
// made as they are.
func (e *Engine) commitProblem(ctx context.Context, marker Marker, outcome workflow.Outcome, markdown string) string {
	if marker.Stage != workflow.StageExecute || outcome != workflow.OutcomeDone || !e.commits() || !e.inRepository(ctx) {
		return ""
	}
	changed, err := e.runFiles(ctx, marker.ID)
	if err != nil || len(changed) == 0 {
		return ""
	}
	commits, bad := commitsOf(markdown)
	if bad != "" {
		return fmt.Sprintf(commitBadLineFmt, bad)
	}
	if len(commits) == 0 {
		return fmt.Sprintf(commitMissingFmt, commitFormat, strings.Join(changed, ", "))
	}
	example, styled := e.conventionalStyle(ctx)
	sizes := e.changedLines(ctx, changed)
	placed := map[string]bool{}
	for _, c := range commits {
		if attribution.MatchString(c.message) {
			return fmt.Sprintf(commitAttribution, c.message)
		}
		if styled && !conventional.MatchString(c.message) {
			return fmt.Sprintf(commitStyleFmt, example, c.message)
		}
		lines := 0
		for _, file := range c.files {
			if !slices.Contains(changed, file) {
				return fmt.Sprintf(commitUnknownFmt, file)
			}
			if placed[file] {
				return fmt.Sprintf(commitTwiceFmt, file)
			}
			placed[file] = true
			lines += sizes[file]
		}
		if lines > commitLines && len(c.files) > 1 {
			return fmt.Sprintf(commitLargeFmt, c.message, lines, commitLines)
		}
	}
	var left []string
	for _, file := range changed {
		if !placed[file] {
			left = append(left, file)
		}
	}
	if len(left) > 0 {
		return fmt.Sprintf(commitLeftFmt, strings.Join(left, ", "))
	}
	return ""
}

// changedLines are the lines each file changed against the last commit; a
// new file counts all its lines.
func (e *Engine) changedLines(ctx context.Context, files []string) map[string]int {
	sizes := map[string]int{}
	if out, err := e.git(ctx, append([]string{"diff", "HEAD", "--numstat", "--"}, files...)...); err == nil {
		for line := range strings.SplitSeq(out, "\n") {
			fields := strings.SplitN(line, "\t", 3)
			if len(fields) != 3 {
				continue
			}
			// A binary file has "-" for both: it counts as one line.
			added, err := strconv.Atoi(fields[0])
			if err != nil {
				added = 1
			}
			deleted, err := strconv.Atoi(fields[1])
			if err != nil {
				deleted = 0
			}
			sizes[fields[2]] = added + deleted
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

func (e *Engine) git(ctx context.Context, args ...string) (string, error) {
	res, err := e.runner.Run(ctx, "git", args, RunOpts{Cwd: e.host.Cwd(), Timeout: 30 * time.Second, MaxBuffer: 1 << 20}, nil)
	if err != nil {
		return "", err
	}
	if res.Code != 0 {
		return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(res.Stderr))
	}
	return res.Stdout, nil
}

func (e *Engine) inRepository(ctx context.Context) bool {
	out, err := e.git(ctx, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(out) == "true"
}

// conventionalStyle says whether most recent commits start with a type and a
// colon, with one of them.
func (e *Engine) conventionalStyle(ctx context.Context) (string, bool) {
	out, err := e.git(ctx, "log", "-20", "--format=%s")
	if err != nil {
		return "", false
	}
	subjects := strings.Split(strings.TrimSpace(out), "\n")
	if subjects[0] == "" {
		return "", false
	}
	matched, example := 0, ""
	for _, subject := range subjects {
		if conventional.MatchString(subject) {
			matched++
			if example == "" {
				example = subject
			}
		}
	}
	return example, len(subjects) > 0 && matched*2 > len(subjects)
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
	return files, nil
}

// commitRun makes the commits a done run's Execute handoff gives, in order,
// and says how it went.
func (e *Engine) commitRun(ctx context.Context, marker Marker) {
	if !e.commits() || !e.inRepository(ctx) {
		return
	}
	_, markdown, err := e.store.ReadHandoff(marker.ID, workflow.StageExecute)
	if err != nil {
		return
	}
	commits, _ := commitsOf(markdown)
	var made []string
	for _, c := range commits {
		if _, err := e.git(ctx, append([]string{"add", "--all", "--"}, c.files...)...); err != nil {
			e.host.Notify(specpkg.LevelWarning, fmt.Sprintf(commitFailedFmt, err))
			return
		}
		if _, err := e.git(ctx, append([]string{"commit", "--quiet", "--message", c.message, "--"}, c.files...)...); err != nil {
			e.host.Notify(specpkg.LevelWarning, fmt.Sprintf(commitFailedFmt, err))
			return
		}
		head, err := e.git(ctx, "rev-parse", "--short", "HEAD")
		if err != nil {
			head = "HEAD"
		}
		made = append(made, strings.TrimSpace(head)+" "+c.message)
	}
	if len(made) > 0 {
		e.host.Notify(specpkg.LevelInfo, fmt.Sprintf(committedFmt, strings.Join(made, "; ")))
	}
}
