package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/pathguard"
)

const (
	ReadToolName  = "read"
	ListToolName  = "ls"
	EditToolName  = "edit"
	WriteToolName = "write"
	BashToolName  = "bash"

	maxGrepFileBytes = 1 << 20
	maxListingLines  = 2000
	searchSkipDir    = ".git"
)

var ErrMountReadOnly = errors.New("llm: the workflow store is read-only for this tool; use workflow_read / workflow_ls / workflow_grep")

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
	root  string
	mount *Mount
	guard string
	env   []string
	allow func(string) bool
}

type WorkspaceOption func(*workspace)

func WithShellGuard(mode string) WorkspaceOption {
	return func(w *workspace) {
		w.guard = mode
	}
}

func WithOutsideAllow(allow func(string) bool) WorkspaceOption {
	return func(w *workspace) {
		w.allow = allow
	}
}

func (w workspace) outsideAllowed(resolved string) bool {
	return w.allow != nil && w.allow(resolved)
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
	target := strings.TrimSpace(arg)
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
			return key, w.mount.FS, true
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
	abs, err := pathguard.Cwd(dir)
	if err != nil {
		return workspace{}, fmt.Errorf("llm: resolve the workspace: %w", err)
	}
	resolved, err := pathguard.ResolveExisting(abs)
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

func (w workspace) resolve(arg string, mustExist bool) (string, error) {
	target := strings.TrimSpace(arg)
	if target == "" {
		target = "."
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(w.root, target)
	}
	if mustExist {
		resolved, err := pathguard.ResolveExisting(target)
		if err != nil {
			return "", err
		}
		if !pathguard.Within(w.root, resolved) && !w.outsideAllowed(resolved) {
			return "", fmt.Errorf("%w: %s; the allowed root is %s", ErrPathEscape, arg, w.root)
		}
		return resolved, nil
	}
	resolved := pathguard.ResolveLenient(target)
	if !pathguard.Within(w.root, resolved) && !w.outsideAllowed(resolved) {
		return "", fmt.Errorf("%w: %s; the allowed root is %s", ErrPathEscape, arg, w.root)
	}
	return resolved, nil
}

func (w workspace) relative(path string) string {
	relative, err := filepath.Rel(w.root, path)
	if runtime.GOOS == "windows" && (err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator))) {
		if retried, retryErr := filepath.Rel(pathguard.ResolveLenient(w.root), pathguard.ResolveLenient(path)); retryErr == nil {
			relative, err = retried, nil
		}
	}
	if err != nil {
		return path
	}
	return filepath.ToSlash(relative)
}

func builtinTools(w workspace) []Tool {
	writeTools := w
	writeTools.allow = nil
	localTools := w
	localTools.allow = nil
	return []Tool{
		listTool(w),
		writeTool(writeTools),
		bashTool(writeTools),
		readFileTool(w),
		globFilesTool(localTools),
		grepSearchTool(localTools),
		editFileTool(writeTools),
	}
}

type listArgs struct {
	Path string `json:"path,omitempty"`
}

func listTool(w workspace) Tool {
	return Tool{
		Name:        ListToolName,
		Description: "List a directory inside the workspace. Directories carry a trailing slash.",
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"path":{"type":"string"}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed listArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if key, fsys, ok := w.mountKey(parsed.Path); ok {
				entries, err := fs.ReadDir(fsys, key)
				if err != nil {
					return "", err
				}
				names := make([]string, 0, len(entries))
				for _, entry := range entries {
					name := entry.Name()
					if entry.IsDir() {
						name += "/"
					}
					names = append(names, name)
					if len(names) >= maxListingLines {
						break
					}
				}
				return strings.Join(names, "\n"), nil
			}
			resolved, err := w.resolve(parsed.Path, true)
			if err != nil {
				return "", err
			}
			entries, err := os.ReadDir(resolved)
			if err != nil {
				return "", err
			}
			names := make([]string, 0, len(entries))
			for _, entry := range entries {
				name := entry.Name()
				if entry.IsDir() {
					name += "/"
				}
				names = append(names, name)
				if len(names) >= maxListingLines {
					break
				}
			}
			return strings.Join(names, "\n"), nil
		},
	}
}

type writeArgs struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func writeTool(w workspace) Tool {
	return Tool{
		Name:        WriteToolName,
		Description: "Write a file inside the workspace, creating parent directories. The content replaces the file.",
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path","content"],"properties":{"path":{"type":"string"},"content":{"type":"string"}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed writeArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if _, _, ok := w.mountKey(parsed.Path); ok {
				return "", fmt.Errorf("%w: %s", ErrMountReadOnly, parsed.Path)
			}
			resolved, err := w.resolve(parsed.Path, false)
			if err != nil {
				return "", err
			}
			if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
				return "", err
			}
			if err := os.WriteFile(resolved, []byte(parsed.Content), 0o644); err != nil {
				return "", err
			}
			return fmt.Sprintf("wrote %s (%d bytes)", parsed.Path, len(parsed.Content)), nil
		},
	}
}

func DecodeArgs(args json.RawMessage, target any) error {
	trimmed := strings.TrimSpace(string(args))
	if trimmed == "" {
		trimmed = "{}"
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return fmt.Errorf("the tool arguments are not valid: %w", err)
	}
	return nil
}

func WorkspaceTools(root string, opts ...WorkspaceOption) ([]Tool, error) {
	workspace, err := newWorkspace(root)
	if err != nil {
		return nil, err
	}
	for _, option := range opts {
		if option != nil {
			option(&workspace)
		}
	}
	return builtinTools(workspace), nil
}
