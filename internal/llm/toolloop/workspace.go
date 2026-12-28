package toolloop

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/verify"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
)

type Mount struct {
	Prefix string
	FS     fs.FS
}

func WithMount(prefix string, fsys fs.FS) *Mount {
	if fsys == nil {
		return nil
	}
	return &Mount{Prefix: filepath.Clean(prefix), FS: fsys}
}

type workspace struct {
	focus           *verify.Focus
	root            string
	addDirs         []string
	agentDir        string
	mount           *Mount
	guard           string
	env             []string
	outside         guard.Outside
	write           bool
	approve         guard.Approval
	background      *Background
	checkSelector   projectcheck.Selector
	touchedProjects func(context.Context) []projectcheck.Command
	onMutation      func(MutationResult)
}

type WorkspaceOption func(*workspace)

func WithShellApproval(approve guard.Approval) WorkspaceOption {
	return func(w *workspace) {
		w.approve = approve
	}
}

func WithMounted(mount *Mount) WorkspaceOption {
	return func(w *workspace) { w.mount = mount }
}

func WithAgentDir(dir string) WorkspaceOption {
	return func(w *workspace) { w.agentDir = dir }
}

func WithAddDirs(dirs []string) WorkspaceOption {
	return func(w *workspace) {
		normalized := fspath.NormalizeDirs(dirs)
		resolved := make([]string, 0, len(normalized))
		for _, dir := range normalized {
			resolved = append(resolved, fspath.ResolveLenient(dir))
		}
		w.addDirs = resolved
	}
}

func WithBackground(background *Background) WorkspaceOption {
	return func(w *workspace) {
		w.background = background
	}
}

func WithShellGuard(mode string) WorkspaceOption {
	return func(w *workspace) {
		w.guard = mode
	}
}

func WithOutside(outside guard.Outside) WorkspaceOption {
	return func(w *workspace) {
		w.outside = outside
	}
}

func (w workspace) checkPath(ctx context.Context, arg, resolved string) error {
	mode := guard.ReadAccess
	if w.write {
		mode = guard.WriteAccess
	}
	return w.checkAccess(ctx, arg, resolved, mode)
}

func (w workspace) checkAccess(ctx context.Context, arg, resolved string, mode guard.Access) error {
	if w.within(resolved) {
		return nil
	}
	if w.outside == nil {
		return w.escape(arg)
	}
	if err := w.outside(ctx, resolved, mode); err != nil {
		return fmt.Errorf("%w. %w", w.escape(arg), err)
	}
	return nil
}

func (w workspace) escape(arg string) error {
	return fmt.Errorf("%w: %s; %s", ErrPathEscape, arg, w.allowedRoots())
}

func (w workspace) hidden(path string) bool {
	if w.agentDir == "" || fspath.Within(w.root, path) {
		return false
	}
	return fspath.Within(w.agentDir, path)
}

func (w workspace) within(path string) bool {
	if fspath.Within(w.root, path) {
		return true
	}
	if w.hidden(path) {
		return false
	}
	for _, dir := range w.addDirs {
		if fspath.Within(dir, path) {
			return true
		}
	}
	return false
}

func (w workspace) rootFor(path string) string {
	if fspath.Within(w.root, path) {
		return w.root
	}
	for _, dir := range w.addDirs {
		if fspath.Within(dir, path) {
			return dir
		}
	}
	return w.root
}

func (w workspace) allowedRoots() string {
	roots := append([]string{w.root}, w.addDirs...)
	if len(roots) == 1 {
		return fmt.Sprintf("the allowed root is %s", roots[0])
	}
	return "the allowed roots are " + strings.Join(roots, ", ")
}

func (w workspace) withMount(mount *Mount) workspace {
	if mount == nil || mount.FS == nil {
		return w
	}
	w.mount = mount
	return w
}

func (w workspace) mountKey(arg string) (string, fs.FS, bool) {
	if w.mount == nil || w.mount.FS == nil {
		return "", nil, false
	}
	target := fspath.ExpandHome(strings.TrimPrefix(strings.TrimSpace(arg), "@"))
	if target == "" {
		target = "."
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(w.root, target)
	}
	absolute, err := filepath.Abs(target)
	if err != nil {
		return "", nil, false
	}
	cleaned := filepath.Clean(absolute)
	if rel, ok := w.mount.FS.(interface{ Rel(string) (string, bool) }); ok {
		if key, ok := rel.Rel(cleaned); ok {
			return cmp.Or(key, "."), w.mount.FS, true
		}
		return "", nil, false
	}
	rel, err := filepath.Rel(w.mount.Prefix, cleaned)
	if err != nil {
		return "", nil, false
	}
	key := filepath.ToSlash(rel)
	switch {
	case key == ".":
		return ".", w.mount.FS, true
	case key == "..", strings.HasPrefix(key, "../"):
		return "", nil, false
	}
	return key, w.mount.FS, true
}

func newWorkspace(dir string) (workspace, error) {
	abs, err := fspath.Cwd(dir)
	if err != nil {
		return workspace{}, fmt.Errorf("toolloop: resolve the workspace: %w", err)
	}
	resolved, err := fspath.ResolveExisting(abs)
	if err != nil {
		return workspace{}, fmt.Errorf("%w: %s: %w", ErrNoWorkspace, dir, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return workspace{}, fmt.Errorf("%w: %s: %w", ErrNoWorkspace, dir, err)
	}
	if !info.IsDir() {
		return workspace{}, fmt.Errorf("%w: %s is not a directory", ErrNoWorkspace, dir)
	}
	return workspace{root: resolved}, nil
}

func (w workspace) resolve(ctx context.Context, arg string, mustExist bool) (string, error) {
	target := fspath.ExpandHome(strings.TrimSpace(arg))
	if target == "" {
		target = "."
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(w.root, target)
	}
	if mustExist {
		resolved, err := fspath.ResolveUnder(w.root, target, false)
		if err != nil {
			return "", err
		}
		if err := w.checkPath(ctx, arg, resolved); err != nil {
			return "", err
		}
		return resolved, nil
	}
	resolved, err := fspath.ResolveUnder(w.root, target, true)
	if err != nil {
		resolved = target
	}
	if err := w.checkPath(ctx, arg, resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

func (w workspace) resolveRead(ctx context.Context, arg string) (string, error) {
	if target := filepath.Clean(strings.TrimSpace(arg)); spill.Readable(target) {
		return target, nil
	}
	return w.resolve(ctx, arg, true)
}

const maxNearest = 40

func (w workspace) nearest(path string, err error) error {
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for dir := filepath.Dir(path); w.within(dir); dir = filepath.Dir(dir) {
		entries, readErr := os.ReadDir(dir)
		if errors.Is(readErr, fs.ErrNotExist) {
			continue
		}
		if readErr != nil || len(entries) == 0 {
			return err
		}
		names := make([]string, 0, min(len(entries), maxNearest)+1)
		for _, entry := range entries[:min(len(entries), maxNearest)] {
			name := entry.Name()
			if entry.IsDir() {
				name += "/"
			}
			names = append(names, name)
		}
		if more := len(entries) - maxNearest; more > 0 {
			names = append(names, fmt.Sprintf("and %d more", more))
		}
		return fmt.Errorf("%w. The closest directory that exists is %s, with: %s", err, w.relative(dir), strings.Join(names, ", "))
	}
	return err
}

func (w workspace) relative(path string) string {
	return relativePath(w.root, path)
}

func relativePath(root, path string) string {
	relative, err := filepath.Rel(root, path)
	if runtime.GOOS == "windows" && (err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator))) {
		if retried, retryErr := filepath.Rel(fspath.ResolveLenient(root), fspath.ResolveLenient(path)); retryErr == nil {
			relative, err = retried, nil
		}
	}
	if err != nil {
		return path
	}
	return filepath.ToSlash(relative)
}
