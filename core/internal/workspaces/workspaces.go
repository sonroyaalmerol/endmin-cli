// Package workspaces decides which directory a tool call works in and which
// paths a model may use.
package workspaces

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/policy"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
)

var ErrAgentDirPath = errors.New("workflow: the path is inside the harness agent directory")

// Host is the run the workspaces belong to. Its settings are read at each use,
// so a change applies to the next call.
type Host interface {
	SessionID() string
	// WorkDirs are the directories of the run besides its working directory.
	WorkDirs() []string
	ShellGuard() string
	// Attached says whether the user attached the file at a resolved path.
	Attached(resolved string) bool
	// RunFile says whether a path names one of the workflow's own files, which
	// RunFiles serves.
	RunFile(path string) bool
	RunFiles() *toolloop.Mount
}

type Options struct {
	Cwd, AgentDir string
	// Outside decides on a path no directory of the run holds.
	Outside    guard.Outside
	Approve    guard.Approval
	Background *toolloop.Background
	Log        *slog.Logger
}

// Set is one directory with the tools that work in it.
type Set struct {
	Root  string
	Tools []toolloop.Tool
	Index map[string]toolloop.Tool
}

type Table struct {
	host      Host
	opts      Options
	agentRoot string
	// cwd is the working directory resolved; it does not change.
	cwd      string
	agyCache atomic.Pointer[agyReadDirs]

	// mu guards the sets and what they were built for.
	mu   sync.Mutex
	key  string
	sets []Set
}

func New(host Host, opts Options) *Table {
	return &Table{host: host, opts: opts, agentRoot: fspath.ResolveLenient(opts.AgentDir), cwd: fspath.ResolveLenient(opts.Cwd)}
}

// Sets are the workspaces for the directories and shell guard the settings
// hold now, built again only when either changed.
func (t *Table) Sets() []Set {
	dirs, guardMode := t.host.WorkDirs(), t.host.ShellGuard()
	key := guardMode + "\x00" + strings.Join(dirs, "\x00")
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sets == nil || key != t.key {
		t.sets, t.key = t.build(dirs, guardMode), key
	}
	return t.sets
}

func (t *Table) outside(ctx context.Context, resolved string, mode guard.Access) error {
	if mode == guard.ReadAccess && (t.host.Attached(resolved) || spill.Readable(resolved)) {
		return nil
	}
	return t.opts.Outside(ctx, resolved, mode)
}

func (t *Table) build(addDirs []string, guardMode string) []Set {
	roots := append([]string{t.opts.Cwd}, fspath.NormalizeDirs(addDirs)...)
	seen := make(map[string]bool, len(roots))
	sets := make([]Set, 0, len(roots))
	for _, root := range roots {
		resolved := fspath.ResolveLenient(root)
		if seen[resolved] {
			continue
		}
		seen[resolved] = true
		if fspath.Within(t.agentRoot, resolved) {
			t.opts.Log.Debug("workflow: skipping a workspace root inside the agent directory", "root", root)
			continue
		}
		tools, err := toolloop.WorkspaceTools(resolved, toolloop.WithAgentDir(t.agentRoot), toolloop.WithShellGuard(guardMode), toolloop.WithOutside(t.outside), toolloop.WithShellApproval(t.opts.Approve), toolloop.WithBackground(t.opts.Background))
		if err != nil {
			t.opts.Log.Warn("workflow: workspace tools", "root", root, "error", err)
			continue
		}
		sets = append(sets, newSet(resolved, tools))
	}
	return sets
}

// Cwd is the workspace of the working directory; there is none when that lies
// in the agent directory.
func (t *Table) Cwd() (Set, bool) {
	for _, set := range t.Sets() {
		if set.Root == t.cwd {
			return set, true
		}
	}
	return Set{}, false
}

// agyReadDirs are agy's folders for the model, resolved, for one session.
type agyReadDirs struct {
	session string
	list    [2]string
}

// agyDirs are agy's folders for the session, resolved once per session: a
// tool call checks its path against them, and resolving them walks every
// link of their path.
func (t *Table) agyDirs() *agyReadDirs {
	id := t.host.SessionID()
	if dirs := t.agyCache.Load(); dirs != nil && dirs.session == id {
		return dirs
	}
	dirs := &agyReadDirs{session: id}
	dirs.list[0] = fspath.ResolveLenient(agent.AgyToolSchemaDir(t.agentRoot))
	if id != "" {
		dirs.list[1] = fspath.ResolveLenient(agent.AgyStepDir(t.agentRoot, id))
	}
	t.agyCache.Store(dirs)
	return dirs
}

func (t *Table) agyRootOf(resolved string) string {
	if t.agentRoot == "" {
		return ""
	}
	root := ""
	for _, dir := range t.agyDirs().list {
		if dir != "" && fspath.Within(dir, resolved) {
			root = dir
		}
	}
	return root
}

func (t *Table) agyOwned(resolved string) bool {
	return t.agyRootOf(resolved) != ""
}

// agyRead serves a read of what agy keeps for the model under the agent
// directory, in any stage: its MCP tool schemas, which it has the model read
// before a call, and the output of this session's tool calls, which it puts
// in a file when it is long. Refusing those reads leaves the model guessing
// arguments or blind to a result. Only read tools get here, and the files
// hold only what the gate already let through.
func (t *Table) agyRead(name, resolved string) (Set, bool) {
	if t.agentRoot == "" || policy.WorkspaceCanonical(name) != toolloop.ReadToolName {
		return Set{}, false
	}
	root := t.agyRootOf(resolved)
	if root == "" {
		return Set{}, false
	}
	tools, err := toolloop.WorkspaceTools(root)
	if err != nil {
		return Set{}, false
	}
	return newSet(root, tools), true
}

func newSet(root string, tools []toolloop.Tool) Set {
	set := Set{Root: root, Tools: tools, Index: make(map[string]toolloop.Tool, len(tools))}
	for _, tool := range tools {
		set.Index[tool.Name] = tool
	}
	return set
}

func (t *Table) runFileRead(name, root, absolute string) (Set, bool) {
	if policy.WorkspaceCanonical(name) != toolloop.ReadToolName || !t.host.RunFile(absolute) {
		return Set{}, false
	}
	mount := t.host.RunFiles()
	if mount == nil {
		return Set{}, false
	}
	tools, err := toolloop.WorkspaceTools(root, toolloop.WithMounted(mount))
	if err != nil {
		return Set{}, false
	}
	return newSet(root, tools), true
}

func (t *Table) editingWorkspace(name string, paths []string) (Set, error) {
	base, ok := t.Cwd()
	if !ok {
		return Set{}, toolloop.ErrNoWorkspace
	}
	var others []string
	for _, path := range paths {
		set, err := t.For(name, map[string]any{"path": path})
		if err != nil {
			return Set{}, err
		}
		if set.Root != base.Root {
			others = append(others, set.Root)
		}
	}
	if len(others) == 0 {
		return base, nil
	}
	tools, err := toolloop.WorkspaceTools(base.Root, toolloop.WithAgentDir(t.agentRoot), toolloop.WithOutside(t.outside), toolloop.WithAddDirs(others))
	if err != nil {
		return Set{}, err
	}
	return newSet(base.Root, tools), nil
}

// For is the workspace a call of the tool name with input runs in.
func (t *Table) For(name string, input map[string]any) (Set, error) {
	if paths := toolloop.InputEditPaths(input); name == toolloop.EditFileToolName && len(paths) > 0 {
		return t.editingWorkspace(name, paths)
	}
	set, ok := t.Cwd()
	if !ok {
		return Set{}, toolloop.ErrNoWorkspace
	}
	path := policy.InputPath(input)
	if canonical := policy.WorkspaceCanonical(name); canonical == toolloop.RunProgramToolName || canonical == toolloop.BackgroundToolName {
		path, _ = input[cwdKey].(string)
	}
	if path == "" {
		return set, nil
	}
	target := fspath.ExpandHome(strings.TrimPrefix(path, "@"))
	if !filepath.IsAbs(target) {
		target = filepath.Join(set.Root, target)
	}
	absolute, err := filepath.Abs(target)
	if err != nil {
		return Set{}, fmt.Errorf("%w: %s", toolloop.ErrPathEscape, path)
	}
	resolved, err := fspath.ResolveUnder(set.Root, absolute, true)
	if err != nil {
		resolved = absolute
	}
	if agyFiles, ok := t.agyRead(name, resolved); ok {
		return agyFiles, nil
	}
	if runFiles, ok := t.runFileRead(name, set.Root, absolute); ok {
		return runFiles, nil
	}
	// A text the harness saved whole, which it told the model to read.
	if spill.Readable(absolute) && slices.Contains(spillReaders, policy.WorkspaceCanonical(name)) {
		return set, nil
	}
	if t.agentRoot != "" && fspath.Within(t.agentRoot, resolved) {
		return Set{}, fmt.Errorf("%w: %s; this directory is outside the workspace and cannot be read with workspace tools", ErrAgentDirPath, path)
	}
	for _, candidate := range t.Sets() {
		if fspath.Within(candidate.Root, resolved) {
			return candidate, nil
		}
	}
	return set, nil
}

const cwdKey = "cwd"

var pathKeys = append(slices.Clip(policy.InputPathKeys), cwdKey)

var spillReaders = []string{toolloop.ReadToolName, toolloop.ReadFileToolName, toolloop.GrepSearchToolName}

// HasRelativePath says whether input has a relative path Rebase would change.
func HasRelativePath(input map[string]any) bool {
	for _, key := range pathKeys {
		if value, ok := input[key].(string); ok && value != "" && !filepath.IsAbs(fspath.ExpandHome(value)) {
			return true
		}
	}
	return false
}

// Rebase makes the relative paths of input absolute, from root.
func Rebase(input map[string]any, root string) map[string]any {
	params := make(map[string]any, len(input))
	maps.Copy(params, input)
	for _, key := range pathKeys {
		value, ok := params[key].(string)
		if !ok || value == "" {
			continue
		}
		value = fspath.ExpandHome(value)
		if filepath.IsAbs(value) {
			params[key] = value
			continue
		}
		params[key] = filepath.Join(root, value)
	}
	return params
}

// Allowed says whether a model may use path; it asks the user about one
// outside the directories of the run.
func (t *Table) Allowed(ctx context.Context, path string, mode guard.Access) error {
	if path == "" {
		return nil
	}
	cwd, dirs := t.opts.Cwd, t.host.WorkDirs()
	candidate := fspath.ExpandHome(path)
	if !filepath.IsAbs(candidate) {
		if runtime.GOOS == "windows" && policy.RootedLikeUnix(candidate) {
			candidate = filepath.Join(filepath.VolumeName(cwd)+string(filepath.Separator), candidate)
		} else {
			candidate = filepath.Join(cwd, candidate)
		}
	}
	absolute, err := filepath.Abs(candidate)
	if err != nil {
		return err
	}
	resolved := fspath.ResolveLenient(absolute)
	for i := -1; i < len(dirs); i++ {
		root := cwd
		if i >= 0 {
			root = dirs[i]
		}
		rootResolved := fspath.ResolveLenient(root)
		if fspath.Within(rootResolved, resolved) {
			return nil
		}
	}
	if mode == guard.ReadAccess && (t.agyOwned(resolved) || t.host.RunFile(resolved)) {
		return nil
	}
	return t.outside(ctx, resolved, mode)
}
