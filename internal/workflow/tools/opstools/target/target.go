// Package target reads files and runs read-only commands on a target for ops tools that inspect structured output.
package target

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
)

const (
	defaultMaxBytes = 1 << 20
	maxReadBytes    = 4 << 20
)

var ErrTruncated = errors.New("file was cut")

const (
	TargetDescription = `\"local\" for this machine, or an ssh host: an alias from ~/.ssh/config or user@host`
	Schema            = `"target":{"type":"string","description":"` + TargetDescription + `"}`
	DefaultSchema     = `"target":{"type":"string","description":"` + TargetDescription + `. Default local."}`
)

type Runner struct {
	Exec    *remote.Executor
	Resolve func(context.Context, string) (remote.Target, remote.Profile, string, error)
	Check   func(remote.Dialect, string) error
}

func (r Runner) ReadFile(ctx context.Context, target remote.Target, profile remote.Profile, path string, maxBytes int) (string, error) {
	if shell.IsCredentialPath(path) {
		return "", fmt.Errorf("refusing to read credential path %q", path)
	}
	if strings.TrimSpace(path) == "" {
		return "", errors.New("a file path is needed")
	}
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}
	maxBytes = min(maxBytes, maxReadBytes)
	command := readFileCommand(profile.Dialect, path, maxBytes+1)
	result, err := r.Exec.Run(ctx, target, command, remote.DefaultTimeout)
	if err != nil {
		return "", err
	}
	if result.TimedOut {
		return "", fmt.Errorf("reading %s on %s timed out", path, target)
	}
	if result.Code != 0 {
		return "", fmt.Errorf("reading %s on %s: %s", path, target, failureDetail(result))
	}
	if len(result.Stdout) > maxBytes {
		return "", fmt.Errorf("reading %s on %s: %w at %d bytes", path, target, ErrTruncated, maxBytes)
	}
	return result.Stdout, nil
}

func (r Runner) ReadCommand(ctx context.Context, target remote.Target, profile remote.Profile, command string, timeout time.Duration) (remote.Result, error) {
	if r.Check == nil {
		return remote.Result{}, errors.New("no read-only command check is configured")
	}
	if err := r.Check(profile.Dialect, command); err != nil {
		return remote.Result{}, err
	}
	return r.Exec.Run(ctx, target, command, timeout)
}

func (r Runner) ReadSource(ctx context.Context, name, path, command string) (string, string, error) {
	resolved, profile, intro, err := r.Resolve(ctx, name)
	if err != nil {
		return "", "", cancelOr(ctx, err)
	}
	if strings.TrimSpace(path) != "" {
		text, err := r.ReadFile(ctx, resolved, profile, path, 0)
		return text, intro, cancelOr(ctx, err)
	}
	result, err := r.ReadCommand(ctx, resolved, profile, command, remote.DefaultTimeout)
	if err != nil {
		return "", intro, cancelOr(ctx, fmt.Errorf("Not run: %w", err))
	}
	if err := CommandError(command, result); err != nil {
		return "", intro, err
	}
	return result.Stdout, intro, nil
}

func cancelOr(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func CommandError(command string, result remote.Result) error {
	if result.TimedOut {
		return fmt.Errorf("%s timed out after %s", command, result.Duration.Round(time.Second))
	}
	if result.Code == 0 {
		return nil
	}
	return fmt.Errorf("%s: %s", command, failureDetail(result))
}

func failureDetail(result remote.Result) string {
	if detail := strings.TrimSpace(result.Stderr); detail != "" {
		return detail
	}
	return fmt.Sprintf("exit %d", result.Code)
}

func readFileCommand(dialect remote.Dialect, path string, maxBytes int) string {
	if dialect == remote.PowerShell {
		return fmt.Sprintf(`$p = (Resolve-Path -LiteralPath %s -ErrorAction Stop).ProviderPath; $s = [System.IO.File]::OpenRead($p); $b = [byte[]]::new(%d); $n = 0; try { while ($n -lt $b.Length) { $r = $s.Read($b, $n, $b.Length - $n); if ($r -le 0) { break }; $n += $r } } finally { $s.Close() }; [System.Text.Encoding]::UTF8.GetString($b, 0, $n)`, dialect.Quote(path), maxBytes)
	}
	return fmt.Sprintf("head -c %d -- %s", maxBytes, dialect.Quote(path))
}
