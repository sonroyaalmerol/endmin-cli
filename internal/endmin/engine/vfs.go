package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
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

func (e *Engine) workflowRead(raw json.RawMessage) (ToolResult, error) {
	var params workflowReadParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return ToolResult{}, err
	}
	marker, ok := e.liveMarker()
	if !ok {
		return ToolResult{}, errors.New(ErrNoActiveStage)
	}
	cwd := e.host.Cwd()
	if problem := e.store.VirtualReadProblem(cwd, marker, params.Path); problem != "" {
		return ToolResult{}, errors.New(e.runRefusal(marker, problem))
	}
	target := workflow.ResolveInput(cwd, strings.TrimPrefix(strings.TrimSpace(params.Path), "@"))
	data, err := e.store.ReadFile(target)
	if err != nil {
		return ToolResult{}, err
	}
	return ToolResult{Text: windowWorkflowLines(string(data), params.Offset, params.Limit)}, nil
}

// splitCRLFLines splits text into lines and drops the carriage return that
// Windows files leave in front of every newline. Tool output is LF terminated,
// so a file read from a CRLF checkout would otherwise carry a stray `\r` at the
// end of every line and defeat anchored patterns and line comparisons.
func splitCRLFLines(text string) []string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}
	return lines
}

func windowWorkflowLines(text string, offset, limit int) string {
	lines := splitCRLFLines(text)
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

func (e *Engine) workflowLs(raw json.RawMessage) (ToolResult, error) {
	var params workflowListParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return ToolResult{}, err
	}
	key, err := e.virtualListKey(ToolWorkflowLs, params.Path)
	if err != nil {
		return ToolResult{}, err
	}
	if key == "" {
		key = "."
	}
	info, err := e.store.FS.Stat(key)
	if err != nil {
		return ToolResult{}, err
	}
	if !info.IsDir() {
		return ToolResult{Text: fmt.Sprintf("%s  %d  file", info.Name(), info.Size())}, nil
	}
	entries, err := e.store.FS.ReadDir(key)
	if err != nil {
		return ToolResult{}, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			name += "/"
		}
		names = append(names, name)
		if len(names) >= maxWorkflowLines {
			break
		}
	}
	return ToolResult{Text: strings.Join(names, "\n")}, nil
}

func (e *Engine) workflowGrep(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var params workflowGrepParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return ToolResult{}, err
	}
	matcher, err := regexp.Compile(params.Pattern)
	if err != nil {
		return ToolResult{}, err
	}
	marker, ok := e.liveMarker()
	if !ok {
		return ToolResult{}, errors.New(ErrNoActiveStage)
	}
	if e.store.FS == nil {
		return ToolResult{}, errors.New(workflow.ErrReadNotExist)
	}
	cwd := e.host.Cwd()
	target := strings.TrimSpace(params.Path)
	if target == "" {
		target = e.store.Workspace()
	}
	target = workflow.ResolveInput(cwd, strings.TrimPrefix(target, "@"))
	if params.Path != "" && !e.grepSearchRoot(target) {
		if problem := e.store.StageListProblem(cwd, marker, ToolWorkflowGrep, target); problem != "" {
			return ToolResult{}, errors.New(e.runRefusal(marker, problem))
		}
	}
	key, ok := e.store.FS.Rel(target)
	if !ok {
		return ToolResult{}, errors.New(workflow.ErrReadNotExist)
	}
	root := key
	if root == "" {
		root = "."
	}
	if _, err := e.store.FS.Stat(root); err != nil {
		return ToolResult{}, errors.New(workflow.ErrReadNotExist)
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
		for index, line := range splitCRLFLines(string(data)) {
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
		return ToolResult{}, walkErr
	}
	return ToolResult{Text: strings.Join(matches, "\n")}, nil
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
	cwd := e.host.Cwd()
	target := input
	if strings.TrimSpace(target) == "" {
		target = e.store.Workspace()
	}
	if problem := e.store.StageListProblem(cwd, marker, tool, target); problem != "" {
		return "", errors.New(e.runRefusal(marker, problem))
	}
	target = workflow.ResolveInput(cwd, strings.TrimPrefix(strings.TrimSpace(target), "@"))
	key, ok := e.store.FS.Rel(target)
	if !ok {
		return "", errors.New(workflow.ErrReadNotExist)
	}
	return key, nil
}

func (e *Engine) nativeVirtualProblem(path string) string {
	if path == "" || !e.ContainsVirtual(workflow.ResolveInput(e.host.Cwd(), strings.TrimPrefix(path, "@"))) {
		return ""
	}
	return workflow.ErrNativeVirtual
}
