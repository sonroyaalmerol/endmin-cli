package fstools

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/ignore"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/tooldef"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

var globFilesDescription = prompt.New("toolloop/glob_files", `Find files inside the workspace by path glob, sorted lexically. Prefer this over find, fd, tree and ls -R. Uses .gitignore rules unless includeIgnored is set; there is no global excludes file and matching is case-sensitive.`)

const (
	GlobFilesToolName = guard.GlobFiles

	maxGlobFilesLimit     = 1000
	defaultGlobFilesLimit = 200
)

var GlobFilesArgKeys = []string{"pattern", pathKey, "includeIgnored", "limit"}

var GlobFilesRequiredKeys = []string{"pattern"}

type globFilesArgs struct {
	Pattern        string `json:"pattern"`
	Path           string `json:"path,omitempty"`
	IncludeIgnored bool   `json:"includeIgnored,omitempty"`
	Limit          int    `json:"limit,omitempty"`
}

func GlobFilesTool(w Workspace) tooldef.Tool {
	return tooldef.Tool{
		Name:        GlobFilesToolName,
		Parallel:    true,
		Description: globFilesDescription.Text(),
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["pattern"],"properties":{"pattern":{"type":"string"},"path":{"type":"string"},"includeIgnored":{"type":"boolean"},"limit":{"type":"integer","minimum":1,"maximum":1000}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed globFilesArgs
			if err := tooldef.DecodeArgs(args, &parsed); err != nil {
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
			if key, fsys, ok := w.MountKey(parsed.Path); ok {
				stats, err = walkMountFiles(ctx, fsys, key, func(name string, info fs.FileInfo) error {
					if !globMatches(pattern, key, name) {
						return nil
					}
					found = append(found, filepath.Join(w.MountPrefix(), name))
					return nil
				})
			} else {
				resolved, resolveErr := w.ResolveRead(ctx, parsed.Path)
				if resolveErr != nil {
					return "", resolveErr
				}
				rootRel := w.Relative(resolved)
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
	if ignore.Match(pattern, rel) {
		return true
	}
	local := localRelative(root, rel)
	if local == rel {
		return false
	}
	return ignore.Match(pattern, local)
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
