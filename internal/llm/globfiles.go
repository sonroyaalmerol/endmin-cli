package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"io/fs"
	"path"
	"slices"
	"strings"
)

const (
	GlobFilesToolName = "glob_files"

	maxGlobFilesLimit     = 1000
	defaultGlobFilesLimit = 200
)

var GlobFilesArgKeys = []string{"pattern", "path", "includeIgnored", "limit"}

var GlobFilesRequiredKeys = []string{"pattern"}

type globFilesArgs struct {
	Pattern        string `json:"pattern"`
	Path           string `json:"path,omitempty"`
	IncludeIgnored bool   `json:"includeIgnored,omitempty"`
	Limit          int    `json:"limit,omitempty"`
}

func globFilesTool(w workspace) Tool {
	return Tool{
		Name:        GlobFilesToolName,
		Description: "Find files inside the workspace by path glob, sorted lexically. Prefer this over find, fd, tree and ls -R. Uses .gitignore rules unless includeIgnored is set; there is no global excludes file and matching is case-sensitive.",
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["pattern"],"properties":{"pattern":{"type":"string"},"path":{"type":"string"},"includeIgnored":{"type":"boolean"},"limit":{"type":"integer","minimum":1,"maximum":1000}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed globFilesArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if parsed.Limit < 1 {
				parsed.Limit = defaultGlobFilesLimit
			}
			parsed.Limit = min(parsed.Limit, maxGlobFilesLimit)
			pattern := strings.TrimSpace(parsed.Pattern)
			if pattern == "" {
				pattern = "*"
			}
			found := make([]string, 0, 32)
			var stats walkStats
			var err error
			if key, fsys, ok := w.mountKey(parsed.Path); ok {
				stats, err = walkMountFiles(ctx, fsys, key, func(name string, info fs.FileInfo) error {
					if !globMatches(pattern, key, name) {
						return nil
					}
					found = append(found, name)
					return nil
				})
			} else {
				resolved, resolveErr := w.resolve(parsed.Path, true)
				if resolveErr != nil {
					return "", resolveErr
				}
				rootRel := w.relative(resolved)
				stats, err = walkFiles(ctx, w, resolved, parsed.IncludeIgnored, func(abs, rel string, info fs.FileInfo) error {
					if !globMatches(pattern, rootRel, rel) {
						return nil
					}
					found = append(found, rel)
					return nil
				})
			}
			if err != nil {
				return "", err
			}
			slices.Sort(found)
			total := len(found)
			if len(found) > parsed.Limit {
				found = found[:parsed.Limit]
			}
			truncated := "no"
			if stats.truncated {
				truncated = "yes"
			}
			footer := fmt.Sprintf("[%d of %d matches | scanned %d | ignored %d | scan truncated: %s]", len(found), total, stats.entries, stats.ignored, truncated)
			if len(found) == 0 {
				return footer, nil
			}
			return strings.Join(found, "\n") + "\n" + footer, nil
		},
	}
}

func globMatches(pattern, root, rel string) bool {
	if base.MatchIgnore(pattern, rel) {
		return true
	}
	local := localRelative(root, rel)
	if local == rel {
		return false
	}
	return base.MatchIgnore(pattern, local)
}

func localRelative(root, rel string) string {
	if root == "" || root == "." {
		return rel
	}
	if rel == root {
		return path.Base(rel)
	}
	if strings.HasPrefix(rel, root+"/") {
		return rel[len(root)+1:]
	}
	return rel
}
