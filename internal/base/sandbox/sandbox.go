// Package sandbox confines child commands to a workspace.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

type sandboxKey struct{}
type mode string

const (
	readOnly       mode = "read-only"
	workspaceWrite mode = "workspace-write"
)

type sandbox struct {
	root string
	mode mode
}

func parseMode(value string) (mode, error) {
	switch mode(value) {
	case readOnly, workspaceWrite:
		return mode(value), nil
	}
	return "", fmt.Errorf("unknown sandbox mode %q", value)
}

const sandboxCommand = "__endmin-sandbox"

// WithMode fixes the workspace before tools supply their working directory.
func WithMode(ctx context.Context, root, mode string) (context.Context, error) {
	if mode == "" || mode == "off" {
		return ctx, nil
	}
	restriction, err := parseMode(mode)
	if err != nil {
		return nil, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(root) || filepath.Dir(root) == root {
		return nil, errors.New("sandbox needs a workspace below the filesystem root")
	}
	return context.WithValue(ctx, sandboxKey{}, sandbox{root, restriction}), nil
}

func ReadOnly(ctx context.Context) context.Context {
	s, ok := ctx.Value(sandboxKey{}).(sandbox)
	if !ok {
		return ctx
	}
	return context.WithValue(ctx, sandboxKey{}, sandbox{s.root, readOnly})
}

// CommandArgs re-execs endmin so restrictions only affect the command and
// its descendants. No shell is involved in transporting arguments.
func CommandArgs(ctx context.Context, dir string, argv []string) ([]string, error) {
	s, ok := ctx.Value(sandboxKey{}).(sandbox)
	if !ok {
		return policyArgs(ctx, dir, argv)
	}
	if dir == "" {
		dir = s.root
	}
	cwd, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(s.root, cwd)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("sandbox: working directory outside workspace: %s", dir)
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return append([]string{exe, sandboxCommand, string(s.mode), s.root, cwd}, argv...), nil
}

// Main handles only the private child process. Every failure exits
// before the requested command can run without its restrictions.
func Main() {
	a := os.Args
	if len(a) < 2 || a[1] != sandboxCommand {
		return
	}
	code, err := sandboxChild(a[2:])
	if err != nil {
		if _, writeErr := fmt.Fprintln(os.Stderr, "endmin sandbox:", err); writeErr != nil {
			os.Exit(126)
		}
		os.Exit(125)
	}
	os.Exit(code)
}

func sandboxChild(a []string) (int, error) {
	if len(a) < 4 {
		return 0, errors.New("invalid sandbox invocation")
	}
	if mode(a[0]) == confined {
		return confineChild(a)
	}
	restriction, err := parseMode(a[0])
	if err != nil {
		return 0, err
	}
	if err := os.Chdir(a[2]); err != nil {
		return 0, err
	}
	path, err := exec.LookPath(a[3])
	if err != nil {
		return 0, err
	}
	return runRestricted(path, a[3:], a[1], restriction == workspaceWrite)
}
