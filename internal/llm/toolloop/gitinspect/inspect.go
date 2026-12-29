// Package gitinspect is the git_inspect tool: a read-only look at a repository, limited to the paths its caller allows.
package gitinspect

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/tooldef"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	defaultGitLogLimit = 20
	defaultGitRef      = "HEAD"
	maxGitLogLimit     = 200
	shortHashLen       = 7
	actionFile         = "file"
)

var (
	ErrPath             = errors.New("toolloop: git_inspect does not read that path here, which does not say that it is missing")
	errGitInspectRef    = errors.New("ref must name a commit, not an option")
	errGitInspectAction = errors.New("unknown action")
)

type gitInspectArgs struct {
	Action string   `json:"action"`
	Ref    string   `json:"ref,omitempty"`
	Paths  []string `json:"paths,omitempty"`
	Staged bool     `json:"staged,omitempty"`
	Stat   bool     `json:"stat,omitempty"`
	Limit  int      `json:"limit,omitempty"`
}

var gitInspectText = gitInspectDescription.With(map[string]any{"LogLimit": defaultGitLogLimit, "Ref": defaultGitRef})

var gitInspectDescription = prompt.New("toolloop/git_inspect", `Inspect the repository with git, read-only. status: short status with branch. diff: working tree changes (staged for the index, ref to compare against a commit, stat for a summary). log: one line per commit, newest first (limit, default {{.LogLimit}}). show: one commit (ref, default {{.Ref}}), as a stat summary unless paths narrow it. file: exact text at ref (default {{.Ref}}) for one path. tree: list paths at ref, including files deleted locally. Use relative slash paths.`, "LogLimit", "Ref")

// Tool looks at the paths allow accepts, or all without it. A listing tells of
// the others only those named accepts.
func Tool(root string, env []string, allow, named func(string) bool) tooldef.Tool {
	return tooldef.Tool{
		ToolSpec: llm.ToolSpec{
			Name:        guard.GitInspect,
			Description: gitInspectText,
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["action"],"properties":{"action":{"type":"string","enum":["status","diff","log","show","file","tree"]},"ref":{"type":"string"},"paths":{"type":"array","items":{"type":"string"}},"staged":{"type":"boolean"},"stat":{"type":"boolean"},"limit":{"type":"integer","minimum":1}}}`),
		},
		Parallel: true,
		Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args gitInspectArgs
			if err := tooldef.DecodeArgs(raw, &args); err != nil {
				return "", err
			}
			out, err := gitInspect(ctx, git.Open(root, git.WithEnv(env)), args, allow, named)
			if err != nil {
				return "", err
			}
			if args.Action == actionFile || args.Action == "tree" {
				return out, nil
			}
			out = strings.TrimRight(out, "\n")
			if out == "" {
				return "(no output)", nil
			}
			return out, nil
		},
	}
}

func gitInspect(ctx context.Context, g *git.Git, args gitInspectArgs, allow, named func(string) bool) (string, error) {
	ref := strings.TrimSpace(args.Ref)
	if strings.HasPrefix(ref, "-") {
		return "", errGitInspectRef
	}
	switch args.Action {
	case actionFile, "tree":
		if allow != nil {
			if err := checkGitCommitRefs(ctx, g, ref); err != nil {
				return "", err
			}
		}
		if strings.Contains(ref, ":") {
			return "", errors.New("use ref for the commit and paths for file names")
		}
		for _, name := range args.Paths {
			if !fs.ValidPath(name) || name == "." || !filepath.IsLocal(name) || strings.ContainsAny(name, "\\:") {
				return "", errors.New("use workspace-relative slash paths without . or ..")
			}
		}
		if args.Action == actionFile {
			if len(args.Paths) != 1 {
				return "", errors.New("file needs exactly one path")
			}
			if allow != nil && !allow(args.Paths[0]) {
				return "", fmt.Errorf("%w: %s", ErrPath, args.Paths[0])
			}
			data, err := g.FileAt(ctx, cmp.Or(ref, defaultGitRef), args.Paths[0])
			if err != nil {
				return "", err
			}
			if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
				return "", errors.New("git file is not UTF-8 text")
			}
			return string(data), nil
		}
		if allow != nil {
			if err := checkGitPathAllow(ctx, g, ref, args.Paths, allow); err != nil {
				return "", err
			}
		}
		names, err := g.TreeFiles(ctx, cmp.Or(ref, defaultGitRef))
		if err != nil {
			return "", err
		}
		if len(args.Paths) > 0 {
			filtered := names[:0]
			for _, name := range names {
				for _, prefix := range args.Paths {
					if name == prefix || strings.HasPrefix(name, prefix+"/") {
						filtered = append(filtered, name)
						break
					}
				}
			}
			names = filtered
		}
		var others []string
		if allow != nil {
			filtered := names[:0]
			for _, name := range names {
				switch {
				case allow(name):
					filtered = append(filtered, name)
				case named != nil && named(name):
					others = append(others, name)
				}
			}
			names = filtered
		}
		return strings.Join(names, "\n") + tooldef.UnreadNote(others), nil
	case "status":
		if allow != nil {
			if err := checkGitPathAllow(ctx, g, "", args.Paths, allow); err != nil {
				return "", err
			}
		}
		branch, err := g.Branch(ctx)
		if err != nil {
			branch = "HEAD (no commits yet)"
		}
		entries, err := g.Status(ctx, args.Paths...)
		var others []string
		if allow != nil {
			filtered := entries[:0]
			for _, entry := range entries {
				switch {
				case allow(entry.Path) && (entry.From == "" || allow(entry.From)):
					filtered = append(filtered, entry)
				case named != nil && named(entry.Path):
					others = append(others, entry.Path)
				}
			}
			entries = filtered
		}
		return strings.TrimRight(git.StatusText(branch, entries), "\n") + tooldef.UnreadNote(others), err
	case "diff":
		if allow != nil {
			if ref != "" {
				if err := checkGitCommitRefs(ctx, g, ref); err != nil {
					return "", err
				}
			}
			if err := checkGitPathAllow(ctx, g, ref, args.Paths, allow); err != nil {
				return "", err
			}
		}
		opts := git.DiffOptions{From: ref, Cached: args.Staged, Paths: args.Paths}
		if args.Stat {
			stats, err := g.DiffStat(ctx, opts)
			if allow != nil {
				filtered := stats[:0]
				for _, stat := range stats {
					if allow(stat.Path) {
						filtered = append(filtered, stat)
					}
				}
				stats = filtered
			}
			return git.StatText(stats), err
		}
		out, err := g.Diff(ctx, opts)
		if allow != nil {
			out = filterGitPatch(out, allow)
		}
		return out, err
	case "log":
		limit := args.Limit
		if limit <= 0 {
			limit = defaultGitLogLimit
		}
		commits, err := g.Log(ctx, ref, min(limit, maxGitLogLimit))
		var b base.TextBuffer
		for _, c := range commits {
			if len(c.Refs) > 0 {
				b.Addf("%s (%s) %s\n", c.Hash[:min(len(c.Hash), shortHashLen)], strings.Join(c.Refs, ", "), c.Subject)
				continue
			}
			b.Addf("%s %s\n", c.Hash[:min(len(c.Hash), shortHashLen)], c.Subject)
		}
		return b.String(), err
	case "show":
		if allow != nil {
			if err := checkGitCommitRefs(ctx, g, ref); err != nil {
				return "", err
			}
			if err := checkGitPathAllow(ctx, g, ref, args.Paths, allow); err != nil {
				return "", err
			}
		}
		stat := args.Stat || len(args.Paths) == 0
		if allow != nil && stat {
			header, stats, err := g.ShowStat(ctx, cmp.Or(ref, defaultGitRef), args.Paths...)
			if err != nil {
				return "", err
			}
			filtered := stats[:0]
			for _, stat := range stats {
				if allow(stat.Path) {
					filtered = append(filtered, stat)
				}
			}
			return header + git.StatText(filtered), nil
		}
		out, err := g.Show(ctx, cmp.Or(ref, defaultGitRef), stat, args.Paths...)
		if allow != nil {
			out = filterGitPatch(out, allow)
		}
		return out, err
	}
	return "", fmt.Errorf("%w %q: use status, diff, log, show, file or tree", errGitInspectAction, args.Action)
}

func checkGitCommitRefs(ctx context.Context, g *git.Git, ref string) error {
	ref = cmp.Or(ref, defaultGitRef)
	if strings.Contains(ref, ":") {
		return fmt.Errorf("%w: ref %q must name a commit", ErrPath, ref)
	}
	parts := []string{ref}
	if left, right, ok := cutGitRange(ref); ok {
		parts = []string{cmp.Or(left, defaultGitRef), cmp.Or(right, defaultGitRef)}
	}
	for _, part := range parts {
		if _, err := g.ResolveCommit(ctx, part); err != nil {
			return fmt.Errorf("%w: ref %q: %w", ErrPath, part, err)
		}
	}
	return nil
}

func cutGitRange(ref string) (string, string, bool) {
	for _, sep := range []string{"...", ".."} {
		if left, right, ok := strings.Cut(ref, sep); ok {
			return left, right, true
		}
	}
	return "", "", false
}

func checkGitPathAllow(ctx context.Context, g *git.Git, ref string, paths []string, allow func(string) bool) error {
	for _, path := range paths {
		if allow(path) || gitPathIsDir(ctx, g, ref, path) {
			continue
		}
		return fmt.Errorf("%w: %s", ErrPath, path)
	}
	return nil
}

func gitPathIsDir(ctx context.Context, g *git.Git, ref, path string) bool {
	if path == "." || filepath.IsLocal(path) {
		if info, err := os.Stat(filepath.Join(g.Dir, filepath.FromSlash(path))); err == nil {
			return info.IsDir()
		}
	}
	names, err := g.TreeFiles(ctx, cmp.Or(ref, defaultGitRef))
	if err != nil {
		return false
	}
	for _, name := range names {
		if name == path {
			return false
		}
		if strings.HasPrefix(name, path+"/") {
			return true
		}
	}
	return false
}
