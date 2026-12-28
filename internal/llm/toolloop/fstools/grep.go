package fstools

import (
	"bufio"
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
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/ignore"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/tooldef"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	MaxGrepFileBytes = 1 << 20
	bytesPerMiB      = 1 << 20
)

var grepSearchText = grepSearchDescription.With(map[string]any{"MaxFileMiB": MaxGrepFileBytes / bytesPerMiB})

var grepSearchDescription = prompt.New("toolloop/grep_search", `Search workspace files with a regular expression or literal string and return path:line:text matches with optional context. Prefer this over grep, egrep, rg, ag and ack. Files over {{.MaxFileMiB}} MiB and binary files are skipped; .gitignore rules apply unless includeIgnored is set.`, "MaxFileMiB")

const (
	GrepSearchToolName = guard.GrepSearch

	maxGrepSearchLimit     = 500
	defaultGrepSearchLimit = 100
	maxGrepSearchLine      = 300
	filePeekBytes          = 8 << 10
	decimalBase            = 10
	grepOutputBytes        = 4 << 10
)

var GrepSearchArgKeys = []string{"pattern", "literal", pathKey, "include", "exclude", "ignoreCase", "context", "limit", "includeIgnored"}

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
	out     []byte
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

// Skip complete buffered lines before the next possible match, or all
// complete lines when prefix is empty. Leave any partial line for ReadSlice.
func skipCompleteLines(r *bufio.Reader, prefix string) (lines, skipped int, err error) {
	block, err := r.Peek(r.Buffered())
	if err != nil {
		return 0, 0, err
	}
	if prefix != "" {
		if pos := strings.Index(borrow.View(block), prefix); pos >= 0 {
			block = block[:pos]
		}
	}
	n := bytes.LastIndexByte(block, '\n') + 1
	if n == 0 {
		return 0, 0, nil
	}
	lines = bytes.Count(block[:n], []byte("\n"))
	skipped, err = r.Discard(n)
	return lines, skipped, err
}

func (c *grepCollector) file(rel string, r io.Reader) {
	remaining := c.limit - c.matches
	if remaining <= 0 {
		return
	}
	buffered := readers.Get().(*bufio.Reader)
	buffered.Reset(r)
	defer func() {
		buffered.Reset(nil)
		readers.Put(buffered)
	}()
	head, err := buffered.Peek(filePeekBytes)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return
	}
	if fileio.IsBinary(head) {
		c.binary++
		return
	}
	ring := make([][]byte, c.context)
	// Complete lines can be matched directly in the reader's buffer.
	// Keep scratch space only for lines that span multiple reads.
	var partial []byte
	prefix, _ := c.pattern.LiteralPrefix()
	// A regexp can match a replacement rune against invalid UTF-8.
	if c.context != 0 || strings.ContainsRune(prefix, '\uFFFD') {
		prefix = ""
	}
	fileHits := 0
	lastEmitted := -1
	emittedInFile := false
	activeEnd := -1
	emit := func(index int, sep byte, content []byte) {
		c.out = append(c.out, rel...)
		c.out = append(c.out, sep)
		c.out = strconv.AppendInt(c.out, int64(index+1), decimalBase)
		c.out = append(c.out, sep)
		c.out = append(c.out, content...)
		c.out = append(c.out, '\n')
		lastEmitted = index
	}
	openSpan := func(first int) {
		if c.started && (!emittedInFile || first > lastEmitted+1) {
			c.out = append(c.out, "--\n"...)
		}
		c.started = true
		emittedInFile = true
	}
	index := 0
	for {
		if len(partial) == 0 && prefix != "" {
			lines, _, skipErr := skipCompleteLines(buffered, prefix)
			if skipErr != nil {
				break
			}
			index += lines
		}
		line, readErr := buffered.ReadSlice('\n')
		if errors.Is(readErr, bufio.ErrBufferFull) {
			partial = append(partial, line...)
			continue
		}
		if len(partial) > 0 {
			line = append(partial, line...)
			partial = line[:0]
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			break
		}
		if len(line) == 0 && readErr != nil {
			break
		}
		if n := len(line); n > 0 && line[n-1] == '\n' {
			line = line[:n-1]
		}
		if n := len(line); n > 0 && line[n-1] == '\r' {
			line = line[:n-1]
		}
		clipped := line
		if len(clipped) > maxGrepSearchLine {
			clipped = clipped[:maxGrepSearchLine]
		}
		if c.pattern.Match(line) && fileHits < remaining {
			fileHits++
			start := max(index-c.context, 0)
			end := index + c.context
			if end > activeEnd {
				activeEnd = end
			}
			first := max(start, lastEmitted+1)
			openSpan(first)
			for j := first; j < index; j++ {
				emit(j, '-', ring[j%c.context])
			}
			emit(index, ':', clipped)
		} else if activeEnd >= index {
			openSpan(index)
			emit(index, '-', clipped)
		}
		if c.context > 0 {
			slot := ring[index%c.context]
			ring[index%c.context] = append(slot[:0], clipped...)
		}
		if readErr != nil {
			break
		}
		if fileHits == remaining && index >= activeEnd {
			break
		}
		index++
	}
	if fileHits > 0 {
		c.matches += fileHits
		c.files++
	}
}

func GrepSearchTool(w Workspace) tooldef.Tool {
	return tooldef.Tool{
		Name:        GrepSearchToolName,
		Parallel:    true,
		Description: grepSearchText,
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["pattern"],"properties":{"pattern":{"type":"string"},"literal":{"type":"boolean"},"path":{"type":"string"},"include":{"type":"array","items":{"type":"string"}},"exclude":{"type":"array","items":{"type":"string"}},"ignoreCase":{"type":"boolean"},"context":{"type":"integer","minimum":0,"maximum":5},"limit":{"type":"integer","minimum":1,"maximum":500},"includeIgnored":{"type":"boolean"}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed grepSearchArgs
			if err := tooldef.DecodeArgs(args, &parsed); err != nil {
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
				out:     make([]byte, 0, grepOutputBytes),
			}
			var stats walkStats
			if key, fsys, ok := w.MountKey(parsed.Path); ok {
				stats, err = walkMountFiles(ctx, fsys, key, func(name string, info fs.FileInfo) error {
					if !collector.allowedAny(name) {
						return nil
					}
					if info.Size() > MaxGrepFileBytes {
						collector.large++
						return nil
					}
					file, err := fsys.Open(name)
					if err != nil {
						return nil
					}
					collector.file(filepath.Join(w.MountPrefix(), name), file)
					if closeErr := file.Close(); closeErr != nil {
						return nil
					}
					if collector.matches >= collector.limit {
						return fs.SkipAll
					}
					return nil
				})
			} else {
				resolved, resolveErr := w.ResolveRead(ctx, parsed.Path)
				if resolveErr != nil {
					return "", resolveErr
				}
				rootRel := w.Relative(resolved)
				stats, err = walkFiles(ctx, w, resolved, parsed.IncludeIgnored, func(abs, rel string, info fs.FileInfo) error {
					if !collector.allowedAny(rel, localRelative(rootRel, rel)) {
						return nil
					}
					if info.Size() > MaxGrepFileBytes {
						collector.large++
						return nil
					}
					file, err := os.Open(abs)
					if err != nil {
						return nil
					}
					collector.file(rel, file)
					if closeErr := file.Close(); closeErr != nil {
						return nil
					}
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
			collector.out = fmt.Appendf(collector.out, "[%d matches in %d files | limit hit: %s | skipped %d large, %d binary | ignored %d]", collector.matches, collector.files, limitHit, collector.large, collector.binary, stats.ignored)
			if collector.matches == 0 {
				collector.out = append(collector.out, edit.From(ctx).Hint(parsed.Pattern)...)
			}
			return borrow.Own(collector.out), nil
		},
	}
}
