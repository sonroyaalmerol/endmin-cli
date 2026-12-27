package toolloop

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/ignore"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/codecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/transaction"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	EditFileToolName = guard.EditFile

	editsKey = "edits"
	pathKey  = "path"
)

const (
	bytesPerKiB = 1 << 10
	bytesPerMiB = 1 << 20
)

var (
	editFileText   = editFileDescription.With(map[string]any{"HiddenNote": hiddenNote})
	grepSearchText = grepSearchDescription.With(map[string]any{"MaxFileMiB": maxGrepFileBytes / bytesPerMiB})
	readFileText   = readFileDescription.With(map[string]any{"LineBytes": maxReadFileLineBytes, "OutputKiB": maxReadFileOutputBytes / bytesPerKiB})
)

var (
	editFileDescription    = prompt.New("toolloop/edit_file", `Replace exact text in a workspace file and return a unified diff. Prefer this over sed -i, perl -pi and rewriting whole files. Set replaceAll to replace every occurrence; expectedCount asserts how many occurrences must exist. For one edit give path, old and new. To change several places or files in one call, give edits instead, a list of such edits. They apply in order, so an edit sees the ones before it. No file is written unless every edit fits, and when a write fails the files written before it are restored and the error says what became of each.{{.HiddenNote}}`, "HiddenNote")
	globFilesDescription   = prompt.New("toolloop/glob_files", `Find files inside the workspace by path glob, sorted lexically. Prefer this over find, fd, tree and ls -R. Uses .gitignore rules unless includeIgnored is set; there is no global excludes file and matching is case-sensitive.`)
	grepSearchDescription  = prompt.New("toolloop/grep_search", `Search workspace files with a regular expression or literal string and return path:line:text matches with optional context. Prefer this over grep, egrep, rg, ag and ack. Files over {{.MaxFileMiB}} MiB and binary files are skipped; .gitignore rules apply unless includeIgnored is set.`, "MaxFileMiB")
	readFileDescription    = prompt.New("toolloop/read_file", `Read a file inside the workspace with line numbers. Prefer this over cat, head, tail, sed -n and python for reading files. Streams any offset, clips each line at {{.LineBytes}} bytes, caps output at {{.OutputKiB}} KiB and ends with a lines and bytes footer. An image file (PNG, JPEG, GIF or WebP) is shown to you as the image.`, "LineBytes", "OutputKiB")
	inputReaderDescription = prompt.New("toolloop/input_reader", `Read a supplied review file by its exact path, or working tree source by relative path. Use offset and limit for a range of lines.`)
)

var EditFileArgKeys = []string{pathKey, "old", "new", "replaceAll", "expectedCount", editsKey}

func EditFileRequiredKeys(input map[string]any) []string {
	if _, many := input[editsKey]; many {
		return []string{editsKey}
	}
	return []string{pathKey, "old", "new"}
}

type fileEdit struct {
	Path          string  `json:"path"`
	Old           string  `json:"old"`
	New           *string `json:"new"`
	ReplaceAll    bool    `json:"replaceAll,omitempty"`
	ExpectedCount int     `json:"expectedCount,omitempty"`
}

type editFileArgs struct {
	fileEdit
	Edits []fileEdit `json:"edits,omitempty"`
}

func EditPaths(args json.RawMessage) []string {
	var call struct {
		Edits []struct {
			Path string `json:"path"`
		} `json:"edits"`
	}
	if err := json.Unmarshal(args, &call); err != nil && len(call.Edits) == 0 {
		return nil
	}
	paths := make([]string, len(call.Edits))
	for i, one := range call.Edits {
		paths[i] = one.Path
	}
	return paths
}

func InputEditPaths(input map[string]any) []string {
	edits, given := input[editsKey]
	if !given {
		return nil
	}
	args, err := json.Marshal(map[string]any{editsKey: edits})
	if err != nil {
		return nil
	}
	return EditPaths(args)
}

func editFileTool(w workspace) Tool {
	return Tool{
		Name:        EditFileToolName,
		Description: editFileText,
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"},"replaceAll":{"type":"boolean"},"expectedCount":{"type":"integer","minimum":1},"edits":{"type":"array","minItems":1,"items":{"type":"object","additionalProperties":false,"required":["path","old","new"],"properties":{"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"},"replaceAll":{"type":"boolean"},"expectedCount":{"type":"integer","minimum":1}}}}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed editFileArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if parsed.Edits == nil {
				return w.editFile(ctx, parsed.fileEdit)
			}
			if parsed.fileEdit != (fileEdit{}) {
				return "", errors.New("give either edits or path, old and new, not both")
			}
			if len(parsed.Edits) == 0 {
				return "", errors.New("the list of edits is empty")
			}
			return w.editFiles(ctx, parsed.Edits)
		},
	}
}

func (w workspace) editFile(ctx context.Context, one fileEdit) (string, error) {
	resolved, err := w.editTarget(ctx, one)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return "", w.nearest(resolved, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	content := borrow.Own(data)
	crlf := edit.UsesCRLF(content)
	if crlf {
		content = strings.ReplaceAll(content, "\r\n", "\n")
	}
	done, err := one.replace(ctx, resolved, content)
	if err != nil {
		if errors.Is(err, edit.ErrClash) {
			edit.From(ctx).Note(resolved, content)
		}
		return "", err
	}
	return writeEdit(ctx, resolved, one.Path, content, done.text, crlf, info.Mode().Perm(), done.hunks, done.note)
}

func (w workspace) editFiles(ctx context.Context, edits []fileEdit) (string, error) {
	const refused = "no file was written, as edits[%d] failed: %w"
	resolved := make([]string, len(edits))
	for i, one := range edits {
		var err error
		if resolved[i], err = w.editTarget(ctx, one); err != nil {
			return "", fmt.Errorf(refused, i, err)
		}
	}
	ledger := edit.From(ctx)
	files := make([]*transaction.File, 0, len(edits))
	notes := make(map[string]string, len(edits))
	for i, one := range edits {
		at := slices.IndexFunc(files, func(file *transaction.File) bool { return file.Path == resolved[i] })
		if at < 0 {
			file, err := transaction.Open(resolved[i], one.Path)
			if err != nil {
				return "", fmt.Errorf(refused, i, w.nearest(resolved[i], err))
			}
			at, files = len(files), append(files, file)
		}
		file := files[at]
		done, err := one.replace(ctx, file.Path, file.After)
		if err != nil {
			switch {
			case !file.Changed() && errors.Is(err, edit.ErrClash):
				ledger.Note(file.Path, file.Before)
			case errors.Is(err, edit.ErrClash):
				err = fmt.Errorf("%s: %w, after the earlier edits of this call; read the file and send all of them again", file.Shown, edit.ErrClash)
			case file.Changed():
				err = fmt.Errorf("%w\nThat is the text as the earlier edits of this call would leave it, not what the file holds", err)
			}
			return "", fmt.Errorf(refused, i, err)
		}
		file.After = done.text
		notes[file.Path] += done.note
	}
	if err := transaction.Apply(ctx, files); err != nil {
		return "", err
	}
	reports := make([]string, 0, len(files)+1)
	written := 0
	for _, file := range files {
		if !file.Changed() {
			reports = append(reports, file.Shown+": not written, as its edits cancel out")
			continue
		}
		written++
		ledger.Note(file.Path, file.After)
		reports = append(reports, editReport(ctx, file.Shown, file.Before, file.After, nil, notes[file.Path]))
	}
	reports = append(reports, fmt.Sprintf("wrote %d file(s)", written))
	return strings.Join(reports, "\n"), nil
}

func (w workspace) editTarget(ctx context.Context, one fileEdit) (string, error) {
	if one.Path == "" {
		return "", errors.New("the path is empty")
	}
	if one.Old == "" {
		return "", errors.New("the old string is empty")
	}
	if one.New == nil {
		return "", errors.New("the new string is missing; give \"\" to delete the old string")
	}
	if strings.ReplaceAll(one.Old, "\r\n", "\n") == strings.ReplaceAll(*one.New, "\r\n", "\n") {
		return "", errors.New("the old and new strings are identical")
	}
	if _, _, ok := w.mountKey(one.Path); ok {
		return "", fmt.Errorf("%w: %s", ErrMountReadOnly, one.Path)
	}
	return w.resolve(ctx, one.Path, true)
}

type replaced struct {
	text  string
	hunks []edit.Hunk
	note  string
}

func (one fileEdit) replace(ctx context.Context, resolved, content string) (replaced, error) {
	old := strings.ReplaceAll(one.Old, "\r\n", "\n")
	replacement := strings.ReplaceAll(*one.New, "\r\n", "\n")
	offsets := matchOffsets(content, old)
	if len(offsets) == 0 && !one.ReplaceAll && one.ExpectedCount <= 1 {
		result, err := edit.From(ctx).Reconcile(resolved, one.Path, content, old, replacement)
		if err == nil {
			return replaced{text: result.Text, note: result.Note}, nil
		}
		if !errors.Is(err, edit.ErrUnknown) {
			return replaced{}, err
		}
	}
	if one.ExpectedCount > 0 && len(offsets) != one.ExpectedCount {
		return replaced{}, fmt.Errorf("expected %d occurrence(s) of the old string in %s, found %d", one.ExpectedCount, one.Path, len(offsets))
	}
	if len(offsets) == 0 {
		if lineNo, line, ok := closestLine(content, old); ok {
			return replaced{}, fmt.Errorf(OldStringAbsent+" in %s\nclosest line %d: %s", one.Path, lineNo, line)
		}
		return replaced{}, fmt.Errorf(OldStringAbsent+" in %s%s", one.Path, edit.From(ctx).Hint(old))
	}
	if len(offsets) > 1 && !one.ReplaceAll {
		numbers := make([]string, 0, min(len(offsets), 10))
		for _, offset := range offsets[:min(len(offsets), 10)] {
			numbers = append(numbers, fmt.Sprintf("%d", strings.Count(content[:offset], "\n")+1))
		}
		return replaced{}, fmt.Errorf("the old string occurs %d times in %s at lines %s; add context or set replaceAll", len(offsets), one.Path, strings.Join(numbers, ", "))
	}
	updated, hunks := applyEdits(content, old, replacement, offsets)
	return replaced{updated, hunks, fmt.Sprintf("\nreplaced %d occurrence(s)", len(offsets))}, nil
}

func editReport(ctx context.Context, shown, content, updated string, hunks []edit.Hunk, note string) string {
	if hunks == nil {
		hunks = edit.Lines(content, updated)
	}
	return edit.Unified(shown, content, updated, hunks) + note + codecheck.Note(shown, content, updated) + prosecheck.Note(shown, content, updated) + edit.From(ctx).Check(content, updated)
}

func writeEdit(ctx context.Context, path, shown, content, updated string, crlf bool, mode fs.FileMode, hunks []edit.Hunk, note string) (string, error) {
	out := updated
	if crlf {
		out = strings.ReplaceAll(updated, "\n", "\r\n")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(out); err != nil {
		return "", errors.Join(err, f.Close())
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	edit.From(ctx).Note(path, updated)
	return editReport(ctx, shown, content, updated, hunks, note), nil
}

func matchOffsets(content, old string) []int {
	if old == "" {
		return nil
	}
	offsets := make([]int, 0, 4)
	start := 0
	for {
		index := strings.Index(content[start:], old)
		if index < 0 {
			break
		}
		position := start + index
		offsets = append(offsets, position)
		start = position + len(old)
	}
	return offsets
}

func closestLine(content, old string) (int, string, bool) {
	oldLines := strings.Split(old, "\n")
	needle := strings.Join(strings.Fields(oldLines[0]), "")
	if needle == "" {
		return 0, "", false
	}
	for index, line := range strings.Split(content, "\n") {
		stripped := strings.Join(strings.Fields(line), "")
		if strings.Contains(stripped, needle) {
			return index + 1, strings.TrimSpace(line), true
		}
	}
	return 0, "", false
}

func applyEdits(content, old, replacement string, offsets []int) (string, []edit.Hunk) {
	buffer := make([]byte, 0, len(content))
	changes := make([]edit.Hunk, 0, len(offsets))
	oldCount := 1 + strings.Count(old[:len(old)-1], "\n")
	newCount := oldCount + strings.Count(replacement, "\n") - strings.Count(old, "\n")
	last := 0
	oldLine := 0
	newLine := 0
	for _, offset := range offsets {
		chunk := content[last:offset]
		buffer = append(buffer, chunk...)
		newlines := strings.Count(chunk, "\n")
		oldLine += newlines
		newLine += newlines
		oldStart := oldLine
		newStart := newLine
		changes = append(changes, edit.Hunk{From: oldStart, FromEnd: oldStart + oldCount, To: newStart, ToEnd: newStart + newCount})
		buffer = append(buffer, replacement...)
		newLine += strings.Count(replacement, "\n")
		oldLine += strings.Count(old, "\n")
		last = offset + len(old)
	}
	buffer = append(buffer, content[last:]...)
	return string(buffer), changes
}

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

func globFilesTool(w workspace) Tool {
	return Tool{
		Name:        GlobFilesToolName,
		Parallel:    true,
		Description: globFilesDescription.Text(),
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
					found = append(found, filepath.Join(w.mount.Prefix, name))
					return nil
				})
			} else {
				resolved, resolveErr := w.resolveRead(ctx, parsed.Path)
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

func grepSearchTool(w workspace) Tool {
	return Tool{
		Name:        GrepSearchToolName,
		Parallel:    true,
		Description: grepSearchText,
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
				out:     make([]byte, 0, grepOutputBytes),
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
					file, err := fsys.Open(name)
					if err != nil {
						return nil
					}
					collector.file(filepath.Join(w.mount.Prefix, name), file)
					if closeErr := file.Close(); closeErr != nil {
						return nil
					}
					if collector.matches >= collector.limit {
						return fs.SkipAll
					}
					return nil
				})
			} else {
				resolved, resolveErr := w.resolveRead(ctx, parsed.Path)
				if resolveErr != nil {
					return "", resolveErr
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

const (
	ReadFileToolName = guard.ReadFile

	maxReadFileScanBytes   = 32 << 20
	maxReadFileOutputBytes = 48 << 10
	maxReadFileLineBytes   = 2000
	// ReadLineClippedNote says how to see a line read_file clipped.
	ReadLineClippedNote  = "\n[Lines past 2000 bytes were clipped. Search one with grep_search, whose matches show where in the line, or print it in parts with run_script.]"
	maxReadFileLimit     = 5000
	defaultReadFileLimit = 2000
)

var ReadFileArgKeys = []string{pathKey, "offset", "limit"}

var ReadFileRequiredKeys = []string{pathKey}

type readFileArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	// StartLine and EndLine are how other agents' tools ask for lines.
	StartLine      int `json:"start_line,omitempty"`
	EndLine        int `json:"end_line,omitempty"`
	StartLineCamel int `json:"startLine,omitempty"`
	EndLineCamel   int `json:"endLine,omitempty"`
}

// lines takes a range of lines as an offset and a limit.
func (a *readFileArgs) lines() {
	a.StartLine = cmp.Or(a.StartLine, a.StartLineCamel)
	a.EndLine = cmp.Or(a.EndLine, a.EndLineCamel)
	if a.Offset == 0 && a.StartLine > 0 {
		a.Offset = a.StartLine
	}
	if a.Limit == 0 && a.EndLine > 0 {
		a.Limit = a.EndLine - max(a.Offset, 1) + 1
	}
}

func readFileTool(w workspace) Tool {
	return Tool{
		Name:        ReadFileToolName,
		Parallel:    true,
		Description: readFileText,
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"type":"string"},"offset":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1,"maximum":5000}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			text, _, err := readFile(ctx, w, args, false)
			return text, err
		},
		RunImages: func(ctx context.Context, args json.RawMessage) (string, []llm.Image, error) {
			return readFile(ctx, w, args, true)
		},
	}
}

func readFile(ctx context.Context, w workspace, args json.RawMessage, images bool) (string, []llm.Image, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	var parsed readFileArgs
	if err := DecodeArgs(args, &parsed); err != nil {
		return "", nil, err
	}
	if !llm.IsImageFile(parsed.Path) {
		out, err := readText(ctx, w, parsed)
		return out, nil, err
	}
	if !images {
		return "", nil, fmt.Errorf("%s is an image, which this caller cannot show you", parsed.Path)
	}
	img, err := readImage(ctx, w, parsed.Path)
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("The image %s (%s, %d KB):", parsed.Path, img.MediaType, len(img.Data)>>10), []llm.Image{img}, nil
}

// readImage reads an image file of the workspace, or of its mount.
func readImage(ctx context.Context, w workspace, path string) (llm.Image, error) {
	if key, fsys, ok := w.mountKey(path); ok {
		data, err := fs.ReadFile(fsys, key)
		if err != nil {
			return llm.Image{}, err
		}
		return llm.PrepareImage(data)
	}
	resolved, err := w.resolve(ctx, path, true)
	if err != nil {
		return llm.Image{}, err
	}
	return llm.ReadImage(resolved)
}

func (parsed *readFileArgs) normalizeRange() {
	parsed.lines()
	if parsed.Offset < 1 {
		parsed.Offset = 1
	}
	if parsed.Limit < 1 {
		parsed.Limit = defaultReadFileLimit
	}
	parsed.Limit = min(parsed.Limit, maxReadFileLimit)
}

func InputReader(files map[string]string, sourceRead func(path string, line, limit int) (string, error)) Tool {
	files = maps.Clone(files)
	t := readFileTool(workspace{})
	t.Description = inputReaderDescription.Text()
	t.RunImages = nil
	t.Run = func(ctx context.Context, args json.RawMessage) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var parsed readFileArgs
		if err := DecodeArgs(args, &parsed); err != nil {
			return "", err
		}
		parsed.normalizeRange()
		if data, ok := files[parsed.Path]; ok {
			return readFileContent(strings.NewReader(data), int64(len(data)), parsed)
		}
		if sourceRead != nil {
			return sourceRead(parsed.Path, parsed.Offset, parsed.Limit)
		}
		return "", errors.New("use the exact handoff or diff path from the review request, or a relative source path")
	}
	return t
}

func readText(ctx context.Context, w workspace, parsed readFileArgs) (string, error) {
	parsed.normalizeRange()
	if key, fsys, ok := w.mountKey(parsed.Path); ok {
		info, err := fs.Stat(fsys, key)
		if err != nil {
			return "", err
		}
		if info.IsDir() {
			return "", fmt.Errorf("%s is a directory; use %s", parsed.Path, ListToolName)
		}
		file, err := fsys.Open(key)
		if err != nil {
			return "", err
		}
		text, readErr := readFileContent(file, info.Size(), parsed)
		closeErr := file.Close()
		if readErr != nil {
			return "", readErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		return text, nil
	}
	resolved, err := w.resolveRead(ctx, parsed.Path)
	if err != nil {
		return "", err
	}
	// Opened first and asked through its descriptor: the path is
	// handed to the kernel once.
	file, err := os.Open(resolved)
	if err != nil {
		return "", w.nearest(resolved, err)
	}
	info, err := file.Stat()
	if err != nil || info.IsDir() {
		closeErr := file.Close()
		if err == nil {
			err = fmt.Errorf("%s is a directory; use %s", parsed.Path, ListToolName)
		}
		return "", errors.Join(err, closeErr)
	}
	// The edit ledger must see the same bytes as the reader, even if a
	// formatter replaces the path while this descriptor is open.
	var reader io.Reader = file
	var snapshot []byte
	ledger := edit.From(ctx)
	if ledger != nil && info.Mode().IsRegular() && info.Size() >= 0 && info.Size() <= edit.MaxVersionBytes {
		data := make([]byte, info.Size()+1)
		n, err := io.ReadFull(file, data)
		switch err {
		case io.EOF, io.ErrUnexpectedEOF:
			snapshot = data[:n]
			reader = bytes.NewReader(snapshot)
		case nil:
			// The file grew. Stream the rest without keeping an unbounded version.
			reader = io.MultiReader(bytes.NewReader(data), file)
		default:
			return "", errors.Join(err, file.Close())
		}
	}
	text, readErr := readFileContent(reader, info.Size(), parsed)
	closeErr := file.Close()
	if readErr != nil {
		return "", readErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	if snapshot != nil {
		ledger.Note(resolved, borrow.Own(snapshot))
	}
	return text, nil
}

// readers are the buffered readers read_file reads through, kept between
// calls: each is 64 KiB, which a call would otherwise allocate anew.
var readers = sync.Pool{New: func() any { return bufio.NewReaderSize(nil, 64<<10) }}

func readFileContent(reader io.Reader, size int64, args readFileArgs) (string, error) {
	buffered := readers.Get().(*bufio.Reader)
	buffered.Reset(reader)
	defer func() {
		buffered.Reset(nil)
		readers.Put(buffered)
	}()
	head, err := buffered.Peek(filePeekBytes)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return "", err
	}
	if fileio.IsBinary(head) {
		return "", errors.New("the file is binary")
	}
	budget := llm.NewByteBudget(maxReadFileOutputBytes, readOutputHint(size, head, args.Limit))
	lineNo := 0
	bytesRead := int64(0)
	shown := 0
	firstShown := 0
	lastShown := 0
	shownBytes := 0
	widthClipped := false
	outputTruncated := false
	scanTruncated := false
	// ReadSlice returns a complete line unless it fills the reader. In that
	// case the first fragment already contains all the bytes we can show.
	var prefix [maxReadFileLineBytes]byte
	lineOpen := false
	flush := func(text []byte) {
		lineNo++
		if lineNo >= args.Offset && shown < args.Limit && !outputTruncated {
			if lineOpen {
				text = prefix[:]
				widthClipped = true
			} else {
				text = bytes.TrimSuffix(bytes.TrimSuffix(text, []byte("\n")), []byte("\r"))
				if len(text) > maxReadFileLineBytes {
					text = text[:maxReadFileLineBytes]
					widthClipped = true
				}
			}
			if budget.WriteLine(lineNo, text) {
				shown++
				if firstShown == 0 {
					firstShown = lineNo
				}
				lastShown = lineNo
				shownBytes += len(text)
			} else {
				outputTruncated = true
			}
		}
		lineOpen = false
	}
	done := false
	for !done {
		// After the requested range we need only the total line count.
		// Near the scan cap keep the usual line-by-line stopping point.
		if shown >= args.Limit && !lineOpen && bytesRead+int64(buffered.Buffered()) < maxReadFileScanBytes {
			lines, skipped, skipErr := skipCompleteLines(buffered, "")
			if skipErr != nil {
				return "", skipErr
			}
			lineNo += lines
			bytesRead += int64(skipped)
		}
		fragment, readErr := buffered.ReadSlice('\n')
		bytesRead += int64(len(fragment))
		switch {
		case readErr == nil:
			flush(fragment)
		case errors.Is(readErr, bufio.ErrBufferFull):
			if !lineOpen {
				copy(prefix[:], fragment)
				lineOpen = true
			}
		case errors.Is(readErr, io.EOF):
			if lineOpen || len(fragment) > 0 {
				flush(fragment)
			}
			done = true
		default:
			return "", readErr
		}
		if !done && bytesRead >= maxReadFileScanBytes {
			if lineOpen {
				flush(nil)
			}
			scanTruncated = true
			break
		}
		// Once the output budget is spent there is nothing left to write, so
		// scanning the rest of the file would only burn I/O to count lines.
		if !done && budget.Reason() == "bytes" {
			scanTruncated = true
			break
		}
	}
	reason := "none"
	switch {
	case budget.Reason() == "bytes":
		reason = "bytes"
	case shown >= args.Limit && lineNo > lastShown:
		reason = "lines"
	case widthClipped:
		reason = "line-width"
	}
	sizeShown := size
	if sizeShown < 0 {
		sizeShown = bytesRead
	}
	lineStart := firstShown
	if lineStart == 0 {
		lineStart = args.Offset
	}
	// The footer goes after the last line, which ends in a newline, in the
	// same buffer, number by number: the output is copied nowhere.
	out := append(budget.Bytes(), "[lines "...)
	if lastShown < lineStart {
		// An empty body has no line range; "5-0" would read as a real one.
		out = append(out, '0')
	} else {
		out = strconv.AppendInt(out, int64(lineStart), decimalBase)
		out = append(out, '-')
		out = strconv.AppendInt(out, int64(lastShown), decimalBase)
	}
	out = append(out, " of "...)
	if scanTruncated {
		out = append(out, "≥"...)
	}
	out = strconv.AppendInt(out, int64(lineNo), decimalBase)
	out = append(out, " | bytes shown "...)
	out = strconv.AppendInt(out, int64(shownBytes), decimalBase)
	out = append(out, " of "...)
	out = strconv.AppendInt(out, sizeShown, decimalBase)
	out = append(out, " | truncated: "...)
	out = append(out, reason...)
	if reason == "lines" || reason == "bytes" {
		out = append(out, " | read on with offset "...)
		out = strconv.AppendInt(out, int64(lastShown+1), decimalBase)
	}
	out = append(out, ']')
	if widthClipped {
		out = append(out, ReadLineClippedNote...)
	}
	return borrow.Own(out), nil
}

// Estimate numbered output from the sample already read for binary detection.
// Short lines need proportionally more space for numbering. A small request
// should not reserve the full output budget just because the file is large.
func readOutputHint(size int64, head []byte, limit int) int {
	const footer = 128
	if size <= 0 {
		if len(head) == 0 {
			return footer
		}
		return 4 << 10
	}
	lines := bytes.Count(head, []byte("\n"))
	if lines == 0 {
		return min(len(head), maxReadFileLineBytes) + 8 + footer
	}
	average := (bytes.LastIndexByte(head, '\n') + 1) / lines
	body := min(int64(average)*int64(limit), size, maxReadFileOutputBytes)
	numbers := min(int(body)/average+1, limit) * 7
	return min(int(body)+numbers, maxReadFileOutputBytes) + footer
}

const maxWalkEntries = 100_000

type walkStats struct {
	entries   int
	ignored   int
	escaped   int
	truncated bool
}

func walkFiles(ctx context.Context, w workspace, root string, includeIgnored bool, visit func(abs, rel string, info fs.FileInfo) error) (walkStats, error) {
	var stats walkStats
	base := w.rootFor(root)
	var matcher *ignore.Matcher
	if !includeIgnored {
		matcher = ignore.New(base)
	}
	outsideRoot := !w.within(root)
	err := filepath.WalkDir(root, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		stats.entries++
		if stats.entries > maxWalkEntries {
			stats.truncated = true
			return fs.SkipAll
		}
		if current != root && (w.hidden(current) || outsideRoot && !fspath.ReadableBelow(root, current)) {
			stats.escaped++
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel := w.relative(current)
		matcherRel := rel
		if matcher != nil && base != w.root {
			matcherRel = relativePath(base, current)
		}
		if entry.IsDir() {
			if current == root {
				return nil
			}
			if entry.Name() == searchSkipDir {
				stats.ignored++
				return fs.SkipDir
			}
			if matcher != nil && matcher.Ignored(matcherRel, true) {
				stats.ignored++
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			resolved, err := fspath.ResolveExisting(current)
			if err != nil {
				return nil
			}
			if !w.within(resolved) {
				stats.escaped++
				return nil
			}
			info, err := os.Stat(resolved)
			if err != nil {
				return nil
			}
			if info.IsDir() {
				stats.ignored++
				return nil
			}
			if matcher != nil && matcher.Ignored(matcherRel, false) {
				stats.ignored++
				return nil
			}
			return visit(current, rel, info)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		if matcher != nil && matcher.Ignored(matcherRel, false) {
			stats.ignored++
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		return visit(current, rel, info)
	})
	return stats, err
}

func walkMountFiles(ctx context.Context, fsys fs.FS, root string, visit func(name string, info fs.FileInfo) error) (walkStats, error) {
	var stats walkStats
	err := fs.WalkDir(fsys, root, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		stats.entries++
		if stats.entries > maxWalkEntries {
			stats.truncated = true
			return fs.SkipAll
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		return visit(name, info)
	})
	return stats, err
}
