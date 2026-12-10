package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/ignore"
)

const (
	GrepSearchToolName = "grep_search"

	maxGrepSearchLimit     = 500
	defaultGrepSearchLimit = 100
	maxGrepSearchLine      = 300
)

var GrepSearchArgKeys = []string{"pattern", "literal", "path", "include", "exclude", "ignoreCase", "context", "limit", "includeIgnored"}

var GrepSearchRequiredKeys = []string{"pattern"}

type grepSearchArgs struct {
	Pattern        string   `json:"pattern"`
	Literal        bool     `json:"literal,omitempty"`
	Path           string   `json:"path,omitempty"`
	Include        []string `json:"include,omitempty"`
	Exclude        []string `json:"exclude,omitempty"`
	IgnoreCase     bool     `json:"ignoreCase,omitempty"`
	Context        int      `json:"context,omitempty"`
	Limit          int      `json:"limit,omitempty"`
	IncludeIgnored bool     `json:"includeIgnored,omitempty"`
}

type grepCollector struct {
	pattern *regexp.Regexp
	context int
	limit   int
	include []string
	exclude []string
	matches int
	files   int
	large   int
	binary  int
	out     []string
	started bool
}

func (c *grepCollector) allowedAny(names ...string) bool {
	if len(c.include) > 0 {
		matched := false
		for _, pattern := range c.include {
			for _, name := range names {
				if ignore.Match(pattern, name) {
					matched = true
					break
				}
			}
		}
		if !matched {
			return false
		}
	}
	for _, pattern := range c.exclude {
		for _, name := range names {
			if ignore.Match(pattern, name) {
				return false
			}
		}
	}
	return true
}

func (c *grepCollector) file(rel string, data []byte) {
	lines := splitSearchLines(data)
	if len(lines) == 0 {
		return
	}
	remaining := c.limit - c.matches
	if remaining <= 0 {
		return
	}
	hits := make([]int, 0, 8)
	hitSet := make(map[int]bool, 8)
	for index, line := range lines {
		if !c.pattern.MatchString(line) {
			continue
		}
		hits = append(hits, index)
		hitSet[index] = true
		if len(hits) >= remaining {
			break
		}
	}
	if len(hits) == 0 {
		return
	}
	c.matches += len(hits)
	c.files++
	type span struct {
		start int
		end   int
	}
	spans := make([]span, 0, len(hits))
	for _, hit := range hits {
		start := hit - c.context
		if start < 0 {
			start = 0
		}
		end := hit + c.context
		if end >= len(lines) {
			end = len(lines) - 1
		}
		if len(spans) > 0 && start <= spans[len(spans)-1].end+1 {
			if end > spans[len(spans)-1].end {
				spans[len(spans)-1].end = end
			}
			continue
		}
		spans = append(spans, span{start: start, end: end})
	}
	for _, item := range spans {
		if c.started {
			c.out = append(c.out, "--")
		}
		c.started = true
		for index := item.start; index <= item.end; index++ {
			line := lines[index]
			if len(line) > maxGrepSearchLine {
				line = line[:maxGrepSearchLine]
			}
			if hitSet[index] {
				c.out = append(c.out, fmt.Sprintf("%s:%d:%s", rel, index+1, line))
			} else {
				c.out = append(c.out, fmt.Sprintf("%s-%d-%s", rel, index+1, line))
			}
		}
	}
}

func splitSearchLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for index := range lines {
		lines[index] = strings.TrimSuffix(lines[index], "\r")
	}
	return lines
}

func grepSearchTool(w workspace) Tool {
	return Tool{
		Name:        GrepSearchToolName,
		Description: "Search workspace files with a regular expression or literal string and return path:line:text matches with optional context. Prefer this over grep, egrep, rg, ag and ack. Files over 1 MiB and binary files are skipped; .gitignore rules apply unless includeIgnored is set.",
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["pattern"],"properties":{"pattern":{"type":"string"},"literal":{"type":"boolean"},"path":{"type":"string"},"include":{"type":"array","items":{"type":"string"}},"exclude":{"type":"array","items":{"type":"string"}},"ignoreCase":{"type":"boolean"},"context":{"type":"integer","minimum":0,"maximum":5},"limit":{"type":"integer","minimum":1,"maximum":500},"includeIgnored":{"type":"boolean"}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed grepSearchArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			expression := parsed.Pattern
			if parsed.Literal {
				expression = regexp.QuoteMeta(expression)
			}
			if parsed.IgnoreCase {
				expression = "(?i)" + expression
			}
			compiled, err := regexp.Compile(expression)
			if err != nil {
				return "", fmt.Errorf("the pattern is not a regular expression: %w", err)
			}
			if parsed.Limit < 1 {
				parsed.Limit = defaultGrepSearchLimit
			}
			parsed.Limit = min(parsed.Limit, maxGrepSearchLimit)
			parsed.Context = max(parsed.Context, 0)
			parsed.Context = min(parsed.Context, 5)
			collector := &grepCollector{
				pattern: compiled,
				context: parsed.Context,
				limit:   parsed.Limit,
				include: parsed.Include,
				exclude: parsed.Exclude,
				out:     make([]string, 0, 32),
			}
			var stats walkStats
			if key, fsys, ok := w.mountKey(parsed.Path); ok {
				stats, err = walkMountFiles(ctx, fsys, key, func(name string, info fs.FileInfo) error {
					if !collector.allowedAny(name) {
						return nil
					}
					if info.Size() > maxGrepFileBytes {
						collector.large++
						return nil
					}
					data, err := fs.ReadFile(fsys, name)
					if err != nil {
						return nil
					}
					if isBinary(data) {
						collector.binary++
						return nil
					}
					collector.file(name, data)
					if collector.matches >= collector.limit {
						return fs.SkipAll
					}
					return nil
				})
			} else {
				resolved, err := w.resolve(parsed.Path, true)
				if err != nil {
					return "", err
				}
				rootRel := w.relative(resolved)
				stats, err = walkFiles(ctx, w, resolved, parsed.IncludeIgnored, func(abs, rel string, info fs.FileInfo) error {
					if !collector.allowedAny(rel, localRelative(rootRel, rel)) {
						return nil
					}
					if info.Size() > maxGrepFileBytes {
						collector.large++
						return nil
					}
					data, err := os.ReadFile(abs)
					if err != nil {
						return nil
					}
					if isBinary(data) {
						collector.binary++
						return nil
					}
					collector.file(rel, data)
					if collector.matches >= collector.limit {
						return fs.SkipAll
					}
					return nil
				})
			}
			if err != nil {
				return "", err
			}
			limitHit := "no"
			if collector.matches >= collector.limit {
				limitHit = "yes"
			}
			footer := fmt.Sprintf("[%d matches in %d files | limit hit: %s | skipped %d large, %d binary | ignored %d]", collector.matches, collector.files, limitHit, collector.large, collector.binary, stats.ignored)
			if len(collector.out) == 0 {
				return footer, nil
			}
			return strings.Join(collector.out, "\n") + "\n" + footer, nil
		},
	}
}
