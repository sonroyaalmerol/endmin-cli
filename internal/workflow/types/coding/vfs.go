package coding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/ignore"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

type workflowReadParams struct {
	Path   string `json:"path"`
	Offset int    `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

type workflowListParams struct {
	Path string `json:"path"`
}

type workflowGrepParams struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path,omitempty"`
}

func (e *Engine) workflowRead(raw json.RawMessage) (adapter.ToolResult, error) {
	var params workflowReadParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return adapter.ToolResult{}, err
	}
	marker, ok := e.liveMarker()
	if !ok {
		return adapter.ToolResult{}, errors.New(ErrNoActiveStage)
	}
	cwd := e.store.Workspace()
	if problem := e.store.VirtualReadProblem(cwd, marker, params.Path); problem != "" {
		return adapter.ToolResult{}, errors.New(problem)
	}
	target := workflow.ResolveInput(cwd, strings.TrimPrefix(strings.TrimSpace(params.Path), "@"))
	data, err := e.store.ReadFile(target)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	return adapter.ToolResult{Text: windowWorkflowLines(string(data), params.Offset, params.Limit)}, nil
}

// workflowHandoffRead reads a stage handoff of the active run by stage name,
// defaulting to the latest one before the current stage, through the same
// readability gate and line window as workflow_read.
func (e *Engine) workflowHandoffRead(raw json.RawMessage) (adapter.ToolResult, error) {
	var params struct {
		Stage  string `json:"stage"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return adapter.ToolResult{}, err
	}
	marker, ok := e.liveMarker()
	if !ok {
		return adapter.ToolResult{}, errors.New(ErrNoActiveStage)
	}
	stage := -1
	if name := strings.ToLower(strings.TrimSpace(params.Stage)); name != "" {
		// A stage's folder name, such as 01_research, is accepted too:
		// models copy it from the store paths they have seen.
		stage = slices.IndexFunc(workflow.Stages[:], func(spec workflow.StageSpec) bool { return spec.Name == name || spec.Folder == name })
		if stage < 0 {
			return adapter.ToolResult{}, fmt.Errorf(ErrUnknownHandoffStageFmt, params.Stage)
		}
	} else {
		for s := marker.Stage - 1; s >= 0; s-- {
			if _, err := e.store.ReadFile(e.store.ArtifactPath(marker.ID, s)); err == nil {
				stage = s
				break
			}
		}
		if stage < 0 {
			return adapter.ToolResult{}, errors.New(ErrNoHandoffYet)
		}
	}
	read, err := json.Marshal(workflowReadParams{Path: e.store.ArtifactPath(marker.ID, stage), Offset: params.Offset, Limit: params.Limit})
	if err != nil {
		return adapter.ToolResult{}, err
	}
	return e.workflowRead(read)
}

func windowWorkflowLines(text string, offset, limit int) string {
	lines := codegraph.SplitLines(text)
	if offset > 1 {
		if offset > len(lines) {
			return ""
		}
		lines = lines[offset-1:]
	}
	if limit <= 0 || limit > maxWorkflowLines {
		limit = maxWorkflowLines
	}
	if limit < len(lines) {
		lines = lines[:limit]
	}
	return strings.Join(lines, "\n")
}

func (e *Engine) workflowLs(raw json.RawMessage) (adapter.ToolResult, error) {
	var params workflowListParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return adapter.ToolResult{}, err
	}
	key, err := e.virtualListKey(ToolWorkflowLs, params.Path)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	if key == "" {
		key = "."
	}
	info, err := e.store.FS.Stat(key)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	if !info.IsDir() {
		return adapter.ToolResult{Text: fmt.Sprintf("%s  %d  file", info.Name(), info.Size())}, nil
	}
	entries, err := e.store.FS.ReadDir(key)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	marker, _ := e.liveMarker()
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		// A file the stage may not read is left out, so the listing never
		// offers what a read then refuses.
		if !e.readableUnder(marker, filepath.ToSlash(filepath.Join(key, name))) {
			continue
		}
		if entry.IsDir() {
			name += "/"
		}
		names = append(names, name)
		if len(names) >= maxWorkflowLines {
			break
		}
	}
	return adapter.ToolResult{Text: strings.Join(names, "\n")}, nil
}

// readableUnder says whether the stage may read the store file key, or for a
// directory any file under it.
func (e *Engine) readableUnder(marker spec.Marker, key string) bool {
	found := false
	err := fs.WalkDir(e.store.FS, key, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if e.store.VirtualReadProblem(e.store.Workspace(), marker, filepath.Join(e.store.Workspace(), filepath.FromSlash(name))) == "" {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return err == nil && found
}

func (e *Engine) workflowGrep(ctx context.Context, raw json.RawMessage) (adapter.ToolResult, error) {
	var params workflowGrepParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return adapter.ToolResult{}, err
	}
	matcher, err := regexp.Compile(params.Pattern)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	marker, ok := e.liveMarker()
	if !ok {
		return adapter.ToolResult{}, errors.New(ErrNoActiveStage)
	}
	if e.store.FS == nil {
		return adapter.ToolResult{}, errors.New(workflow.ErrReadNotExist)
	}
	cwd := e.store.Workspace()
	target := strings.TrimSpace(params.Path)
	if target == "" {
		target = e.store.Workspace()
	}
	target = workflow.ResolveInput(cwd, strings.TrimPrefix(target, "@"))
	if params.Path != "" && !e.grepSearchRoot(target) {
		if problem := e.store.StageListProblem(cwd, marker, ToolWorkflowGrep, target); problem != "" {
			return adapter.ToolResult{}, errors.New(problem)
		}
	}
	key, ok := e.store.FS.Rel(target)
	if !ok {
		return adapter.ToolResult{}, errors.New(workflow.ErrReadNotExist)
	}
	root := key
	if root == "" {
		root = "."
	}
	if _, err := e.store.FS.Stat(root); err != nil {
		return adapter.ToolResult{}, errors.New(workflow.ErrReadNotExist)
	}
	matches := make([]string, 0, 32)
	walkErr := fs.WalkDir(e.store.FS, root, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			if foreignRunDir(marker.ID, name) {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		absolute := filepath.Join(e.store.Workspace(), filepath.FromSlash(name))
		if e.store.VirtualReadProblem(cwd, marker, absolute) != "" {
			return nil
		}
		info, err := entry.Info()
		if err != nil || info.Size() > maxWorkflowGrepLen {
			return nil
		}
		data, err := e.store.FS.ReadFile(name)
		if err != nil {
			return nil
		}
		for index, line := range codegraph.SplitLines(string(data)) {
			if !matcher.MatchString(line) {
				continue
			}
			matches = append(matches, formatWorkflowMatch(absolute, index+1, line))
			if len(matches) >= maxWorkflowGrep {
				return fs.SkipAll
			}
		}
		return nil
	})
	if walkErr != nil {
		return adapter.ToolResult{}, walkErr
	}
	return adapter.ToolResult{Text: strings.Join(matches, "\n")}, nil
}

func (e *Engine) grepSearchRoot(target string) bool {
	return target == filepath.Clean(e.store.Workspace()) || target == filepath.Clean(e.store.RunsDir())
}

func foreignRunDir(id, name string) bool {
	rest, ok := strings.CutPrefix(name, "runs/")
	if !ok || strings.Contains(rest, "/") {
		return false
	}
	return rest != id
}

func formatWorkflowMatch(name string, line int, text string) string {
	return name + ":" + strconv.Itoa(line) + ": " + strings.TrimSpace(text)
}

func (e *Engine) virtualListKey(tool, input string) (string, error) {
	marker, ok := e.liveMarker()
	if !ok {
		return "", errors.New(ErrNoActiveStage)
	}
	if e.store.FS == nil {
		return "", errors.New(workflow.ErrReadNotExist)
	}
	// The workflow_* tools reach only the store, so a relative path names a
	// store file; against the project it could never exist.
	cwd := e.store.Workspace()
	target := input
	if strings.TrimSpace(target) == "" {
		target = e.store.Workspace()
	}
	if problem := e.store.StageListProblem(cwd, marker, tool, target); problem != "" {
		return "", errors.New(problem)
	}
	target = workflow.ResolveInput(cwd, strings.TrimPrefix(strings.TrimSpace(target), "@"))
	key, ok := e.store.FS.Rel(target)
	if !ok {
		return "", errors.New(workflow.ErrReadNotExist)
	}
	return key, nil
}

func (e *Engine) nativeVirtualProblem(marker spec.Marker, tool, path string) string {
	cwd := e.host.Cwd()
	target := workflow.ResolveInput(cwd, strings.TrimPrefix(path, "@"))
	if path == "" || !e.ContainsVirtual(target) {
		return ""
	}
	if tool == "edit" || tool == "write" {
		return workflow.ErrNativeVirtual
	}
	return e.store.StageReadProblem(cwd, marker, target)
}

func (e *Engine) RunFiles() (string, fs.FS) {
	marker, ok := e.liveMarker()
	if !ok || e.store.FS == nil {
		return "", nil
	}
	return e.store.Workspace(), stageFiles{engine: e, marker: marker}
}

type stageFiles struct {
	engine *Engine
	marker spec.Marker
}

func (f stageFiles) Rel(abs string) (string, bool) {
	return f.engine.store.FS.Rel(abs)
}

func (f stageFiles) visible(op, name string) error {
	if fs.ValidPath(name) && f.engine.readableUnder(f.marker, name) {
		return nil
	}
	return &fs.PathError{Op: op, Path: name, Err: fs.ErrNotExist}
}

func (f stageFiles) Open(name string) (fs.File, error) {
	if err := f.visible("open", name); err != nil {
		return nil, err
	}
	return f.engine.store.FS.Open(name)
}

func (f stageFiles) Stat(name string) (fs.FileInfo, error) {
	if err := f.visible("stat", name); err != nil {
		return nil, err
	}
	return f.engine.store.FS.Stat(name)
}

func (f stageFiles) ReadDir(name string) ([]fs.DirEntry, error) {
	if err := f.visible("readdir", name); err != nil {
		return nil, err
	}
	entries, err := f.engine.store.FS.ReadDir(name)
	return slices.DeleteFunc(entries, func(entry fs.DirEntry) bool {
		return !f.engine.readableUnder(f.marker, filepath.ToSlash(filepath.Join(name, entry.Name())))
	}), err
}

type storeFiles struct {
	store workflow.Store
}

func (f storeFiles) ReadFile(path string) ([]byte, error) {
	return f.store.ReadFile(path)
}

func (f storeFiles) WriteFile(path string, data []byte, perm fs.FileMode) error {
	return f.store.WriteFile(path, data, perm)
}

func (f storeFiles) Stat(path string) (fs.FileInfo, error) {
	return f.store.Stat(path)
}

func (e *Engine) files() storeFiles {
	return storeFiles{store: e.store}
}

func (e *Engine) ContainsVirtual(path string) bool {
	if e.store.FS == nil {
		return false
	}
	return e.store.FS.Contains(path)
}

func (e *Engine) ReadVirtual(path string) ([]byte, error) {
	marker, ok := e.liveMarker()
	if !ok {
		return nil, errors.New(ErrNoActiveStage)
	}
	cwd := e.host.Cwd()
	if problem := e.store.VirtualReadProblem(cwd, marker, path); problem != "" {
		return nil, errors.New(problem)
	}
	target := workflow.ResolveInput(cwd, strings.TrimPrefix(strings.TrimSpace(path), "@"))
	return e.store.ReadFile(target)
}

func (e *Engine) Close() error {
	if stop := e.stopScope.Load(); stop != nil {
		(*stop)()
	}
	e.scopeChecks.Wait()
	return errors.Join(e.store.Close(), e.browser.Close())
}

const (
	discoveryWalkLimit = 50000
	sourceReadLimit    = 1 << 20
)

var (
	errWalkLimitReached = errors.New("source walk limit reached")
)

func discoveryRoot(ctx context.Context, runner adapter.Runner, cwd string) string {
	abs, err := filepath.Abs(cwd)
	if err != nil {
		abs = cwd
	}
	if runner == nil {
		return abs
	}
	root, err := git.Open(cwd).Toplevel(ctx)
	if err != nil || root == "" {
		return abs
	}
	return filepath.Clean(filepath.FromSlash(root))
}

func walkSources(ctx context.Context, root string, fn func(rel string) error) error {
	return walkSourceScope(ctx, root, "", fn)
}

func walkSourceScope(ctx context.Context, root, scope string, fn func(rel string) error) error {
	matcher := ignore.New(root)
	visited := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		visited++
		if visited > discoveryWalkLimit {
			return errWalkLimitReached
		}
		if path == root {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		// Visit ancestors so ignores and symlink checks apply at each level,
		// but never descend into siblings of a requested file or directory.
		if scope != "" && rel != scope && !strings.HasPrefix(rel, scope+"/") {
			if !entry.IsDir() {
				return nil
			}
			if !strings.HasPrefix(scope, rel+"/") {
				return fs.SkipDir
			}
		}
		if entry.IsDir() {
			if fspath.SkipPathPart(entry.Name()) || matcher.Ignored(rel, true) {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if fspath.SkipPathPart(entry.Name()) || matcher.Ignored(rel, false) {
			return nil
		}
		if !SourcePath(rel) {
			return nil
		}
		return fn(rel)
	})
	if errors.Is(err, errWalkLimitReached) {
		return nil
	}
	return err
}

func readSource(root, rel string) ([]byte, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	file, err := dir.Open(filepath.FromSlash(rel))
	if err != nil {
		return nil, errors.Join(err, dir.Close())
	}
	info, err := file.Stat()
	if err != nil {
		return nil, errors.Join(err, file.Close(), dir.Close())
	}
	if !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > sourceReadLimit {
		return nil, errors.Join(ErrScoutReadFile, file.Close(), dir.Close())
	}
	// Reserve one extra byte to detect a file that grew after Stat.
	data := make([]byte, info.Size()+1)
	n, err := io.ReadFull(file, data)
	if err == nil {
		err = ErrScoutReadFile
	} else if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = nil
	}
	data = data[:n]
	closeErr := file.Close()
	dirErr := dir.Close()
	if err != nil {
		return nil, errors.Join(err, closeErr, dirErr)
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if dirErr != nil {
		return nil, dirErr
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, ErrScoutReadFile
	}
	return data, nil
}
