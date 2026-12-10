package worker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

const (
	HandoffLimit        = 4096
	reviewDiffMaxBuffer = 48 * 1024
	reviewMaxPaths      = 16
	committedProbeTime  = 2500 * time.Millisecond
)

func AppendReviewEvidence(task, evidence string) string {
	evidence = strings.TrimSpace(evidence)
	if evidence == "" {
		return task
	}
	if len(evidence) > ReviewEvidenceCap {
		evidence = evidence[:ReviewEvidenceCap] + "\n[truncated]"
	}
	return task + fmt.Sprintf(ReviewEvidenceFmt, evidence)
}

func ReviewDiff(ctx context.Context, runner Runner, cwd string, paths []string) (string, error) {
	if len(paths) == 0 || len(paths) > reviewMaxPaths || slices.ContainsFunc(paths, func(path string) bool { return !SourcePath(path) }) {
		return "", errors.New(ErrReviewPaths)
	}
	opts := RunOpts{Cwd: cwd, Timeout: 5 * time.Second, MaxBuffer: reviewDiffMaxBuffer}
	root, err := runner.Run(ctx, "git", []string{"rev-parse", "--show-toplevel"}, opts, nil)
	if err != nil {
		return "", err
	}
	if root.Code != 0 || strings.TrimSpace(root.Stdout) == "" {
		return "", errors.New(ErrReviewWorktree)
	}
	opts.Cwd = strings.TrimSpace(root.Stdout)
	untracked, err := runner.Run(ctx, "git", append([]string{"--literal-pathspecs", "ls-files", "--others", "-z", "--"}, paths...), opts, nil)
	if err != nil {
		return "", err
	}
	if untracked.Code != 0 || untracked.Stdout != "" {
		return "", errors.New(ErrReviewUntracked)
	}
	diff, err := runner.Run(ctx, "git", append([]string{"--literal-pathspecs", "diff", "--no-ext-diff", "--no-textconv", "--no-color", "HEAD", "--"}, paths...), opts, nil)
	if err != nil {
		return "", err
	}
	if diff.Code != 0 || diff.Truncated || strings.TrimSpace(diff.Stdout) == "" {
		return "", errors.New(ErrReviewDiff)
	}
	return diff.Stdout, nil
}

func ReadChangeNote(store workflow.Store, path string) (string, error) {
	data, err := store.ReadFile(path)
	if err != nil {
		return "", err
	}
	if len(data) == 0 || len(data) > HandoffLimit {
		return "", errors.New(ErrHandoffNoteSize)
	}
	return string(data), nil
}
