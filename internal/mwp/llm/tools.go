package llm

import (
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
	"strings"

	"github.com/sonroyaalmerol/snry-agy/internal/pathguard"
)

const (
	ReadToolName  = "read"
	ListToolName  = "ls"
	GrepToolName  = "grep"
	FindToolName  = "find"
	EditToolName  = "edit"
	WriteToolName = "write"
	BashToolName  = "bash"

	maxReadBytes     = 64 << 10
	maxGrepFileBytes = 1 << 20
	maxGrepMatches   = 200
	maxFindResults   = 500
	maxListingLines  = 2000
	searchSkipDir    = ".git"
)

type workspace struct {
	root string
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
		if !pathguard.Within(w.root, resolved) {
			return "", fmt.Errorf("%w: %s", ErrPathEscape, arg)
		}
		return resolved, nil
	}
	resolved := pathguard.ResolveLenient(target)
	if !pathguard.Within(w.root, resolved) {
		return "", fmt.Errorf("%w: %s", ErrPathEscape, arg)
	}
	return resolved, nil
}

func (w workspace) relative(path string) string {
	relative, err := filepath.Rel(w.root, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(relative)
}

func builtinTools(w workspace) []Tool {
	return []Tool{
		readTool(w),
		listTool(w),
		grepTool(w),
		findTool(w),
		editTool(w),
		writeTool(w),
		bashTool(w),
	}
}

type readArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

func readTool(w workspace) Tool {
	return Tool{
		ToolSpec: ToolSpec{
			Name:        ReadToolName,
			Description: "Read a UTF-8 text file inside the workspace, optionally a window of lines. Output is truncated to 64 KiB.",
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"type":"string"},"offset":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1}}}`),
		},
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed readArgs
			if err := decodeArgs(args, &parsed); err != nil {
				return "", err
			}
			resolved, err := w.resolve(parsed.Path, true)
			if err != nil {
				return "", err
			}
			info, err := os.Stat(resolved)
			if err != nil {
				return "", err
			}
			if info.IsDir() {
				return "", fmt.Errorf("%s is a directory; use %s", parsed.Path, ListToolName)
			}
			file, err := os.Open(resolved)
			if err != nil {
				return "", err
			}
			data, readErr := io.ReadAll(io.LimitReader(file, maxReadBytes+1))
			closeErr := file.Close()
			if readErr != nil {
				return "", readErr
			}
			if closeErr != nil {
				return "", closeErr
			}
			truncated := len(data) > maxReadBytes
			if truncated {
				data = data[:maxReadBytes]
			}
			return windowLines(string(data), parsed.Offset, parsed.Limit, truncated), nil
		},
	}
}

func windowLines(text string, offset, limit int, truncated bool) string {
	lines := strings.Split(text, "\n")
	if offset > 1 {
		if offset > len(lines) {
			return ""
		}
		lines = lines[offset-1:]
	}
	if limit > 0 && limit < len(lines) {
		lines = lines[:limit]
	}
	out := strings.Join(lines, "\n")
	if truncated {
		out += "\n[file truncated at 64 KiB]"
	}
	return out
}

type listArgs struct {
	Path string `json:"path,omitempty"`
}

func listTool(w workspace) Tool {
	return Tool{
		ToolSpec: ToolSpec{
			Name:        ListToolName,
			Description: "List a directory inside the workspace. Directories carry a trailing slash.",
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"path":{"type":"string"}}}`),
		},
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed listArgs
			if err := decodeArgs(args, &parsed); err != nil {
				return "", err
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

type grepArgs struct {
	Pattern    string `json:"pattern"`
	Path       string `json:"path,omitempty"`
	IgnoreCase bool   `json:"ignoreCase,omitempty"`
}

func grepTool(w workspace) Tool {
	return Tool{
		ToolSpec: ToolSpec{
			Name:        GrepToolName,
			Description: "Search the workspace with a regular expression and return path:line: text matches. .git is skipped; at most 200 matches.",
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["pattern"],"properties":{"pattern":{"type":"string"},"path":{"type":"string"},"ignoreCase":{"type":"boolean"}}}`),
		},
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var parsed grepArgs
			if err := decodeArgs(args, &parsed); err != nil {
				return "", err
			}
			expression := parsed.Pattern
			if parsed.IgnoreCase {
				expression = "(?i)" + expression
			}
			matcher, err := regexp.Compile(expression)
			if err != nil {
				return "", fmt.Errorf("the pattern is not a regular expression: %w", err)
			}
			resolved, err := w.resolve(parsed.Path, true)
			if err != nil {
				return "", err
			}
			matches, err := w.grep(ctx, resolved, matcher)
			if err != nil {
				return "", err
			}
			return strings.Join(matches, "\n"), nil
		},
	}
}

func (w workspace) grep(ctx context.Context, root string, matcher *regexp.Regexp) ([]string, error) {
	matches := make([]string, 0, 32)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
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
			if path != root && entry.Name() == searchSkipDir {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		if len(matches) >= maxGrepMatches {
			return fs.SkipAll
		}
		info, err := entry.Info()
		if err != nil || info.Size() > maxGrepFileBytes {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		relative := w.relative(path)
		for index, line := range strings.Split(string(data), "\n") {
			if !matcher.MatchString(line) {
				continue
			}
			matches = append(matches, fmt.Sprintf("%s:%d: %s", relative, index+1, strings.TrimSpace(line)))
			if len(matches) >= maxGrepMatches {
				return fs.SkipAll
			}
		}
		return nil
	})
	return matches, err
}

type findArgs struct {
	Pattern string `json:"pattern,omitempty"`
	Path    string `json:"path,omitempty"`
}

func findTool(w workspace) Tool {
	return Tool{
		ToolSpec: ToolSpec{
			Name:        FindToolName,
			Description: "Find files inside the workspace whose base name matches a shell glob. .git is skipped.",
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"pattern":{"type":"string"},"path":{"type":"string"}}}`),
		},
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var parsed findArgs
			if err := decodeArgs(args, &parsed); err != nil {
				return "", err
			}
			resolved, err := w.resolve(parsed.Path, true)
			if err != nil {
				return "", err
			}
			pattern := parsed.Pattern
			if pattern == "" {
				pattern = "*"
			}
			found := make([]string, 0, 32)
			walkErr := filepath.WalkDir(resolved, func(path string, entry fs.DirEntry, walkErr error) error {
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
					if path != resolved && entry.Name() == searchSkipDir {
						return fs.SkipDir
					}
					return nil
				}
				matched, err := filepath.Match(pattern, entry.Name())
				if err != nil {
					return fmt.Errorf("the pattern is not a glob: %w", err)
				}
				if !matched {
					return nil
				}
				found = append(found, w.relative(path))
				if len(found) >= maxFindResults {
					return fs.SkipAll
				}
				return nil
			})
			if walkErr != nil {
				return "", walkErr
			}
			slices.Sort(found)
			return strings.Join(found, "\n"), nil
		},
	}
}

type editArgs struct {
	Path       string `json:"path"`
	Old        string `json:"old"`
	New        string `json:"new"`
	ReplaceAll bool   `json:"replaceAll,omitempty"`
}

func editTool(w workspace) Tool {
	return Tool{
		ToolSpec: ToolSpec{
			Name:        EditToolName,
			Description: "Replace an exact, unique string in a workspace file. Set replaceAll to replace every occurrence.",
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path","old","new"],"properties":{"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"},"replaceAll":{"type":"boolean"}}}`),
		},
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed editArgs
			if err := decodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if parsed.Old == "" {
				return "", errors.New("the old string is empty")
			}
			resolved, err := w.resolve(parsed.Path, false)
			if err != nil {
				return "", err
			}
			data, err := os.ReadFile(resolved)
			if err != nil {
				return "", err
			}
			info, err := os.Stat(resolved)
			if err != nil {
				return "", err
			}
			count := strings.Count(string(data), parsed.Old)
			if count == 0 {
				return "", fmt.Errorf("the old string does not occur in %s", parsed.Path)
			}
			if count > 1 && !parsed.ReplaceAll {
				return "", fmt.Errorf("the old string occurs %d times in %s; add context or set replaceAll", count, parsed.Path)
			}
			updated := strings.ReplaceAll(string(data), parsed.Old, parsed.New)
			if !parsed.ReplaceAll {
				updated = strings.Replace(string(data), parsed.Old, parsed.New, 1)
			}
			if err := os.WriteFile(resolved, []byte(updated), info.Mode().Perm()); err != nil {
				return "", err
			}
			return fmt.Sprintf("edited %s (%d replacement(s))", parsed.Path, count), nil
		},
	}
}

type writeArgs struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func writeTool(w workspace) Tool {
	return Tool{
		ToolSpec: ToolSpec{
			Name:        WriteToolName,
			Description: "Write a file inside the workspace, creating parent directories. The content replaces the file.",
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path","content"],"properties":{"path":{"type":"string"},"content":{"type":"string"}}}`),
		},
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed writeArgs
			if err := decodeArgs(args, &parsed); err != nil {
				return "", err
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

func decodeArgs(args json.RawMessage, target any) error {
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
