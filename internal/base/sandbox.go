package base

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

type sandboxKey struct{}
type sandbox struct{ root, mode string }

const sandboxCommand = "__endmin-sandbox"

// WithSandbox fixes the workspace before tools supply their working directory.
func WithSandbox(ctx context.Context, root, mode string) (context.Context, error) {
	switch mode {
	case "", "off":
		return ctx, nil
	case "workspace-write", "read-only":
	default:
		return nil, fmt.Errorf("unknown sandbox mode %q", mode)
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(root) || filepath.Dir(root) == root {
		return nil, errors.New("sandbox needs a workspace below the filesystem root")
	}
	return context.WithValue(ctx, sandboxKey{}, sandbox{root, mode}), nil
}

// CommandArgs re-execs endmin so restrictions only affect the command and
// its descendants. No shell is involved in transporting arguments.
func CommandArgs(ctx context.Context, dir string, argv []string) ([]string, error) {
	s, ok := ctx.Value(sandboxKey{}).(sandbox)
	if !ok {
		return argv, nil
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
	return append([]string{exe, sandboxCommand, s.mode, s.root, cwd}, argv...), nil
}

// SandboxMain handles only the private child process. Every failure exits
// before the requested command can run without its restrictions.
func SandboxMain() {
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
	if len(a) < 4 || (a[0] != "workspace-write" && a[0] != "read-only") {
		return 0, errors.New("invalid sandbox invocation")
	}
	if err := os.Chdir(a[2]); err != nil {
		return 0, err
	}
	path, err := exec.LookPath(a[3])
	if err != nil {
		return 0, err
	}
	return runRestricted(path, a[3:], a[1], a[0] == "workspace-write")
}
