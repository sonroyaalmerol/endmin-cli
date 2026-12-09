package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/internal/pathguard"
)

func (r *Runtime) readTextFile(_ context.Context, req acp.ReadTextFileParams) (acp.ReadTextFileResult, error) {
	session, err := r.Session(req.SessionID)
	if err != nil {
		return acp.ReadTextFileResult{}, err
	}
	path, err := session.resolvePath(req.Path)
	if err != nil {
		return acp.ReadTextFileResult{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return acp.ReadTextFileResult{}, err
	}
	content := string(data)
	if req.Line != nil || req.Limit != nil {
		lines := strings.Split(content, "\n")
		start := 0
		if req.Line != nil && *req.Line > 1 {
			start = *req.Line - 1
		}
		if start > len(lines) {
			start = len(lines)
		}
		end := len(lines)
		if req.Limit != nil && *req.Limit >= 0 && start+*req.Limit < end {
			end = start + *req.Limit
		}
		content = strings.Join(lines[start:end], "\n")
	}
	return acp.ReadTextFileResult{Content: content}, nil
}

func (r *Runtime) writeTextFile(ctx context.Context, req acp.WriteTextFileParams) error {
	session, err := r.Session(req.SessionID)
	if err != nil {
		return err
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
	return os.WriteFile(path, []byte(req.Content), 0o644)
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
	for _, root := range append([]string{s.cwd}, s.addDirs...) {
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
