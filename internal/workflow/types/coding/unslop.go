package coding

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// Before a run is committed, the prose it wrote goes through the unslop and
// technical writing rules: a fixed check finds what may break them, code
// fixes what needs no judgement, and a reviewer rewrites the rest of what it
// found. Nothing is refused: a rewrite the check does not keep leaves the
// text as it was.

const (
	UnslopSetting = prosecheck.Setting

	unslopDoneFmt     = "Unslop rewrote %d passages of the run's documents and %d commit messages."
	unslopLeftFmt     = "Unslop left %d findings in the run's prose:\n%s"
	unslopErrorFmt    = "Unslop could not finish the rewrite, so some prose has only the fixes that need no judgement: %v"
	unslopAttribution = "the rewrite of a commit message named a model or tool"
)

func (e *Engine) unslops() bool {
	return e.cfg.Setting == nil || e.cfg.Setting(UnslopSetting) != "false"
}

func (e *Engine) rewriter() prosecheck.Rewrite {
	if e.cfg.Rewrite == nil {
		return nil
	}
	return e.cfg.Rewrite.Rewrite
}

// unslop revises the run's documents in place and returns its commits with
// their messages revised.
func (e *Engine) unslop(ctx context.Context, commits []commit) []commit {
	if !e.unslops() {
		return commits
	}
	var errs []error
	var left []prosecheck.Finding
	passages := 0
	for _, c := range commits {
		for _, path := range c.files {
			r, err := e.reviseFile(ctx, path)
			errs = append(errs, err)
			passages += r.Rewritten
			left = append(left, r.Left...)
		}
	}
	messages := make([]string, len(commits))
	for i, c := range commits {
		messages[i] = c.message
	}
	revised, r, err := prosecheck.ReviseMessages(ctx, messages, e.rewriter())
	errs = append(errs, err)
	left = append(left, r.Left...)
	for i := range commits {
		if attribution.MatchString(revised[i]) && !attribution.MatchString(commits[i].message) {
			errs = append(errs, errors.New(unslopAttribution))
			r.Rewritten--
			continue
		}
		commits[i].message = revised[i]
	}
	if passages+r.Rewritten > 0 {
		e.host.Notify(specpkg.LevelInfo, fmt.Sprintf(unslopDoneFmt, passages, r.Rewritten))
	}
	if err := errors.Join(errs...); err != nil {
		e.host.Notify(specpkg.LevelWarning, fmt.Sprintf(unslopErrorFmt, err))
	} else if len(left) > 0 {
		e.host.Notify(specpkg.LevelInfo, fmt.Sprintf(unslopLeftFmt, len(left), prosecheck.List(left)))
	}
	return commits
}

// reviseFile revises one document of the run against how it was at HEAD,
// and writes it back when that changed it.
func (e *Engine) reviseFile(ctx context.Context, path string) (prosecheck.Revision, error) {
	if !prosecheck.Prose(path) {
		return prosecheck.Revision{}, nil
	}
	cwd := e.host.Cwd()
	full := filepath.Join(cwd, filepath.FromSlash(path))
	info, err := os.Stat(full)
	if err != nil || !info.Mode().IsRegular() {
		return prosecheck.Revision{}, nil
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return prosecheck.Revision{}, err
	}
	before, err := git.Open(cwd, git.WithEnv(e.cfg.Env)).FileAt(ctx, "HEAD", path)
	if err != nil {
		before = nil // the run made the file
	}
	r, err := prosecheck.ReviseFile(ctx, path, string(before), string(data), e.rewriter())
	text := r.Text
	if strings.Contains(string(data), "\r\n") {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	if text != string(data) {
		err = errors.Join(err, fileio.WriteAtomic(full, []byte(text), info.Mode().Perm()))
	}
	return r, err
}
