package worker

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	HandoffLimit        = 4096
	reviewDiffMaxBuffer = 48 * 1024
	reviewMaxPaths      = 16
	committedProbeTime  = 2500 * time.Millisecond
)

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

func ReadChangeNote(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			return
		}
	}()
	buffer := make([]byte, HandoffLimit+1)
	n, err := io.ReadFull(file, buffer)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", err
	}
	if n == 0 || n > HandoffLimit {
		return "", errors.New(ErrHandoffNoteSize)
	}
	return string(buffer[:n]), nil
}
