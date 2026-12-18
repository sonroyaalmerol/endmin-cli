package coding

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// Before a run is committed, the prose it wrote goes through the unslop
// rules: a fixed check finds what may break them, code fixes what needs no
// judgement, and a reviewer rewrites the rest of what it found. Nothing is
// refused: a rewrite the check does not keep leaves the text as it was.

const (
	// UnslopSetting turns off the rewrite of a run's prose before its commit.
	UnslopSetting = "workflow.unslop"

	unslopDoneFmt  = "Unslop: %s."
	unslopLeftFmt  = "Unslop left %d findings in the run's prose:\n%s"
	unslopErrorFmt = "Unslop could not ask a reviewer, so only fixes that need no judgement were made: %v"
)

func (e *Engine) unslops() bool {
	return e.cfg.Setting == nil || e.cfg.Setting(UnslopSetting) != "false"
}

// unslopFile is one document of the run, as it was at HEAD and is now.
type unslopFile struct {
	path, before, after, read string
	mode                      os.FileMode
	passages                  []prosecheck.Passage
}

// unslop rewrites the run's documents in place and returns its commits with
// their messages rewritten.
func (e *Engine) unslop(ctx context.Context, commits []commit) []commit {
	if !e.unslops() {
		return commits
	}
	cwd := e.host.Cwd()
	g := git.Open(cwd, git.WithEnv(e.cfg.Env))
	var files []unslopFile
	for _, c := range commits {
		for _, path := range c.files {
			if !prosecheck.Prose(path) {
				continue
			}
			full := filepath.Join(cwd, filepath.FromSlash(path))
			info, err := os.Stat(full)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			data, err := os.ReadFile(full)
			if err != nil {
				continue
			}
			before, err := g.FileAt(ctx, "HEAD", path)
			if err != nil {
				before = nil // the run made the file
			}
			f := unslopFile{path: path, before: string(before), after: string(data), read: string(data), mode: info.Mode().Perm()}
			f.after = prosecheck.Fix(path, f.before, f.after)
			f.passages = prosecheck.Passages(path, f.before, f.after)
			files = append(files, f)
		}
	}
	commits = fixMessages(commits)
	var done []string
	var left []prosecheck.Finding
	var failed error
	for i := range files {
		f := &files[i]
		texts, err := e.rewrite(ctx, passagesOf(f.passages))
		if err != nil {
			failed = err
		}
		for k, p := range f.passages {
			if texts[k] == p.Text {
				left = append(left, p.Found...)
			}
		}
		if rewritten := countChanged(f.passages, texts); rewritten > 0 {
			done = append(done, fmt.Sprintf("rewrote %d passages of %s", rewritten, f.path))
		}
		f.after = prosecheck.Apply(f.after, f.passages, texts)
		if strings.Contains(f.read, "\r\n") {
			f.after = strings.ReplaceAll(f.after, "\n", "\r\n")
		}
		if f.after != f.read {
			if err := base.WriteFileAtomic(filepath.Join(cwd, filepath.FromSlash(f.path)), []byte(f.after), f.mode); err != nil {
				failed = err
			}
		}
	}
	commits, rewritten, messagesLeft, err := e.rewriteMessages(ctx, commits)
	if err != nil {
		failed = err
	}
	left = append(left, messagesLeft...)
	if rewritten > 0 {
		done = append(done, fmt.Sprintf("rewrote %d commit messages", rewritten))
	}
	if len(done) > 0 {
		e.host.Notify(specpkg.LevelInfo, fmt.Sprintf(unslopDoneFmt, strings.Join(done, ", ")))
	}
	if failed != nil {
		e.host.Notify(specpkg.LevelWarning, fmt.Sprintf(unslopErrorFmt, failed))
	} else if len(left) > 0 {
		e.host.Notify(specpkg.LevelInfo, fmt.Sprintf(unslopLeftFmt, len(left), prosecheck.List(left)))
	}
	return commits
}

func passagesOf(found []prosecheck.Passage) []classifier.Passage {
	out := make([]classifier.Passage, len(found))
	for i, p := range found {
		out[i] = classifier.Passage{Text: p.Text, Notes: p.Notes()}
	}
	return out
}

func countChanged(passages []prosecheck.Passage, texts []string) int {
	n := 0
	for i, p := range passages {
		if texts[i] != p.Text {
			n++
		}
	}
	return n
}

// rewrite has the reviewer rewrite passages; without one they come back as
// they were.
func (e *Engine) rewrite(ctx context.Context, passages []classifier.Passage) ([]string, error) {
	out := make([]string, len(passages))
	for i, p := range passages {
		out[i] = p.Text
	}
	if len(passages) == 0 || e.cfg.Rewrite == nil {
		return out, nil
	}
	return e.cfg.Rewrite.Rewrite(ctx, prosecheck.RewriteRules(), passages, prosecheck.Kept, prosecheck.Unchanged)
}

// messageHead is the type and scope a conventional commit starts with, which
// is no prose.
func messageHead(message string) (head, subject string) {
	if loc := conventional.FindStringIndex(message); loc != nil {
		cut := loc[1] - 1
		return message[:cut], message[cut:]
	}
	return "", message
}

// fixMessages makes the fixes that need no judgement in the subject of each
// commit message.
func fixMessages(commits []commit) []commit {
	for i := range commits {
		head, subject := messageHead(commits[i].message)
		commits[i].message = head + prosecheck.FixText(subject)
	}
	return commits
}

// rewriteMessages has the reviewer rewrite the subjects that break rules,
// keeping a rewrite only when it stays one line.
func (e *Engine) rewriteMessages(ctx context.Context, commits []commit) ([]commit, int, []prosecheck.Finding, error) {
	var at []int
	var passages []classifier.Passage
	var found [][]prosecheck.Finding
	for i, c := range commits {
		_, subject := messageHead(c.message)
		if f := prosecheck.CheckText(subject); len(f) > 0 {
			at = append(at, i)
			found = append(found, f)
			passages = append(passages, classifier.Passage{Text: subject, Notes: prosecheck.Passage{Found: f}.Notes()})
		}
	}
	if len(passages) == 0 {
		return commits, 0, nil, nil
	}
	if e.cfg.Rewrite == nil {
		return commits, 0, flatten(found), nil
	}
	texts, err := e.cfg.Rewrite.Rewrite(ctx, prosecheck.RewriteRules(), passages, keptMessage, prosecheck.Unchanged)
	rewritten := 0
	var left []prosecheck.Finding
	for k, i := range at {
		if texts[k] == passages[k].Text {
			left = append(left, found[k]...)
			continue
		}
		head, _ := messageHead(commits[i].message)
		commits[i].message = head + texts[k]
		rewritten++
	}
	return commits, rewritten, left, err
}

// keptMessage keeps a rewritten subject that is one line, names no model and
// passes the check of every passage.
func keptMessage(old, rewritten string) error {
	if strings.Contains(strings.TrimSpace(rewritten), "\n") {
		return fmt.Errorf("a commit message is one line")
	}
	if attribution.MatchString(rewritten) {
		return fmt.Errorf("a commit message names no model, tool or co-author")
	}
	return prosecheck.Kept(old, rewritten)
}

func flatten(found [][]prosecheck.Finding) []prosecheck.Finding {
	var out []prosecheck.Finding
	for _, f := range found {
		out = append(out, f...)
	}
	return out
}
