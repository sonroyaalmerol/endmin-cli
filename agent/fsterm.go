package agent

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/pathguard"
)

func (r *Runtime) readTextFile(_ context.Context, req acp.ReadTextFileParams) (acp.ReadTextFileResult, error) {
	session, err := r.Session(req.SessionID)
	if err != nil {
		return acp.ReadTextFileResult{}, err
	}
	if fsys := r.virtualFS(); fsys != nil {
		if target, ok := virtualTarget(session, fsys, req.Path); ok {
			data, err := fsys.ReadFile(target)
			if err != nil {
				return acp.ReadTextFileResult{}, err
			}
			content := string(data)
			if req.Line != nil || req.Limit != nil {
				content = sliceLines(content, req.Line, req.Limit)
			}
			return acp.ReadTextFileResult{Content: content}, nil
		}
	}
	if path, ok, err := r.scratchTarget(session, req.Path); err != nil {
		return acp.ReadTextFileResult{}, err
	} else if ok {
		data, err := os.ReadFile(path)
		if err != nil {
			return acp.ReadTextFileResult{}, err
		}
		content := string(data)
		if req.Line != nil || req.Limit != nil {
			content = sliceLines(content, req.Line, req.Limit)
		}
		return acp.ReadTextFileResult{Content: content}, nil
	}
	path, err := session.resolvePath(req.Path)
	if err != nil {
		return acp.ReadTextFileResult{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return acp.ReadTextFileResult{}, err
	}
	var content string
	if len(data) > 0 {
		content = unsafe.String(unsafe.SliceData(data), len(data))
	}
	if req.Line != nil || req.Limit != nil {
		content = sliceLines(content, req.Line, req.Limit)
	}
	return acp.ReadTextFileResult{Content: content}, nil
}

func sliceLines(content string, line, limit *int) string {
	count := strings.Count(content, "\n") + 1
	start := 0
	if line != nil && *line > 1 {
		start = *line - 1
	}
	if start > count {
		start = count
	}
	end := count
	if limit != nil && *limit >= 0 && *limit < count-start {
		end = start + *limit
	}
	if start >= end {
		return ""
	}
	if start == 0 && end == count {
		return content
	}
	startOffset := lineStart(content, start)
	endOffset := len(content)
	if end < count {
		endOffset = lineStart(content, end) - 1
	}
	return content[startOffset:endOffset]
}

func lineStart(content string, index int) int {
	offset := 0
	for i := 0; i < index; i++ {
		next := strings.IndexByte(content[offset:], '\n')
		if next < 0 {
			return len(content)
		}
		offset += next + 1
	}
	return offset
}

func (r *Runtime) writeTextFile(ctx context.Context, req acp.WriteTextFileParams) error {
	session, err := r.Session(req.SessionID)
	if err != nil {
		return err
	}
	if fsys := r.virtualFS(); fsys != nil {
		if target, ok := virtualTarget(session, fsys, req.Path); ok {
			return fmt.Errorf("%w: %s", ErrVirtualWrite, target)
		}
	}
	if path, ok, err := r.scratchTarget(session, req.Path); err != nil {
		return err
	} else if ok {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		return os.WriteFile(path, []byte(req.Content), 0o600)
	}
	path, err := session.resolvePath(req.Path)
	if err != nil {
		return err
	}
	outcome, err := r.approve(ctx, session.writeRequest(path))
	if err != nil {
		return err
	}
	if outcome.Outcome != acp.PermissionSelected {
		return fmt.Errorf("%w: %s", ErrPermissionDenied, path)
	}
	option, ok := acp.FindOption(session.writeOptions(), outcome.OptionID)
	if !ok || !acp.IsAllowKind(option.Kind) {
		return fmt.Errorf("%w: %s", ErrPermissionDenied, path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, writeErr := io.WriteString(file, req.Content)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func (s *Session) writeOptions() []acp.PermissionOption {
	return []acp.PermissionOption{
		{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
		{OptionID: "reject-once", Name: "Reject once", Kind: acp.PermissionRejectOnce},
	}
}

func (s *Session) writeRequest(path string) PermissionRequest {
	options := s.writeOptions()
	return PermissionRequest{
		SessionID: s.id,
		Request: acp.PermissionRequest{
			SessionID: s.id,
			ToolCall: acp.ToolCallUpdate{
				ToolCallID: fmt.Sprintf("fs-write-%d", s.rt.perms.nextID()),
				Title:      "Write " + path,
				Kind:       acp.ToolKindEdit,
				Status:     acp.ToolStatusPending,
				Locations:  []acp.ToolCallLocation{{Path: path}},
			},
			Options: options,
		},
		Paths: []string{path},
	}
}

func virtualTarget(session *Session, fsys VirtualFS, raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	target := raw
	if !filepath.IsAbs(target) {
		target = filepath.Join(session.cwd, target)
	}
	absolute, err := filepath.Abs(target)
	if err != nil {
		return "", false
	}
	if !fsys.Contains(absolute) {
		return "", false
	}
	return absolute, true
}

func (r *Runtime) scratchTarget(session *Session, raw string) (string, bool, error) {
	if r.scratch == nil || raw == "" {
		return "", false, nil
	}
	target := raw
	if !filepath.IsAbs(target) {
		target = filepath.Join(session.cwd, target)
	}
	absolute, err := filepath.Abs(target)
	if err != nil {
		return "", false, err
	}
	if session.withinWorkspace(absolute) {
		return "", false, nil
	}
	mapped, ok := r.scratch.Map(absolute)
	if !ok {
		return "", false, nil
	}
	resolved, err := pathguard.ResolveExisting(mapped)
	if err != nil {
		return "", false, err
	}
	root, err := pathguard.ResolveExisting(r.scratch.Path())
	if err != nil {
		return "", false, err
	}
	if !pathguard.Within(root, resolved) {
		return "", false, fmt.Errorf("%w: %s", ErrPathDenied, raw)
	}
	return resolved, true, nil
}

func (s *Session) withinWorkspace(path string) bool {
	resolved, err := pathguard.ResolveExisting(path)
	if err != nil {
		return false
	}
	for i := -1; i < len(s.addDirs); i++ {
		root := s.cwd
		if i >= 0 {
			root = s.addDirs[i]
		}
		rootAbsolute, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		rootResolved, err := pathguard.ResolveExisting(rootAbsolute)
		if err != nil {
			continue
		}
		if pathguard.Within(rootResolved, resolved) {
			return true
		}
	}
	return false
}

func (s *Session) resolvePath(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("%w: empty path", ErrPathDenied)
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(s.cwd, path)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := pathguard.ResolveExisting(absolute)
	if err != nil {
		return "", err
	}
	for i := -1; i < len(s.addDirs); i++ {
		root := s.cwd
		if i >= 0 {
			root = s.addDirs[i]
		}
		rootAbsolute, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		rootResolved, err := pathguard.ResolveExisting(rootAbsolute)
		if err != nil {
			continue
		}
		if pathguard.Within(rootResolved, resolved) {
			return resolved, nil
		}
	}
	return "", fmt.Errorf("%w: %s", ErrPathDenied, path)
}
