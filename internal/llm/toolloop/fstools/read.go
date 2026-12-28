package fstools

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
	"strconv"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/tooldef"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const bytesPerKiB = 1 << 10

var readFileText = readFileDescription.With(map[string]any{"LineBytes": MaxReadFileLineBytes, "OutputKiB": MaxReadFileOutputBytes / bytesPerKiB})

var readFileDescription = prompt.New("toolloop/read_file", `Read a file inside the workspace with line numbers. Prefer this over cat, head, tail, sed -n and python for reading files. Streams any offset, clips each line at {{.LineBytes}} bytes, caps output at {{.OutputKiB}} KiB and ends with a lines and bytes footer. An image file (PNG, JPEG, GIF or WebP) is shown to you as the image.`, "LineBytes", "OutputKiB")

var inputReaderDescription = prompt.New("toolloop/input_reader", `Read a supplied review file by its exact path, or working tree source by relative path. Use offset and limit for a range of lines.`)

const (
	ReadFileToolName = guard.ReadFile

	MaxReadFileScanBytes   = 32 << 20
	MaxReadFileOutputBytes = 48 << 10
	MaxReadFileLineBytes   = 2000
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

func ReadFileTool(w Workspace) tooldef.Tool {
	return tooldef.Tool{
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

func readFile(ctx context.Context, w Workspace, args json.RawMessage, images bool) (string, []llm.Image, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	var parsed readFileArgs
	if err := tooldef.DecodeArgs(args, &parsed); err != nil {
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
func readImage(ctx context.Context, w Workspace, path string) (llm.Image, error) {
	if key, fsys, ok := w.MountKey(path); ok {
		data, err := fs.ReadFile(fsys, key)
		if err != nil {
			return llm.Image{}, err
		}
		return llm.PrepareImage(data)
	}
	resolved, err := w.Resolve(ctx, path)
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

func InputReader(files map[string]string, sourceRead func(path string, line, limit int) (string, error)) tooldef.Tool {
	files = maps.Clone(files)
	t := ReadFileTool(nil)
	t.Description = inputReaderDescription.Text()
	t.RunImages = nil
	t.Run = func(ctx context.Context, args json.RawMessage) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var parsed readFileArgs
		if err := tooldef.DecodeArgs(args, &parsed); err != nil {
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

func readText(ctx context.Context, w Workspace, parsed readFileArgs) (string, error) {
	parsed.normalizeRange()
	if key, fsys, ok := w.MountKey(parsed.Path); ok {
		info, err := fs.Stat(fsys, key)
		if err != nil {
			return "", err
		}
		if info.IsDir() {
			return "", fmt.Errorf("%s is a directory; use %s", parsed.Path, guard.List)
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
	resolved, err := w.ResolveRead(ctx, parsed.Path)
	if err != nil {
		return "", err
	}
	// Opened first and asked through its descriptor: the path is
	// handed to the kernel once.
	file, err := os.Open(resolved)
	if err != nil {
		return "", w.Nearest(resolved, err)
	}
	info, err := file.Stat()
	if err != nil || info.IsDir() {
		closeErr := file.Close()
		if err == nil {
			err = fmt.Errorf("%s is a directory; use %s", parsed.Path, guard.List)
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
	budget := llm.NewByteBudget(MaxReadFileOutputBytes, readOutputHint(size, head, args.Limit))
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
	var prefix [MaxReadFileLineBytes]byte
	lineOpen := false
	flush := func(text []byte) {
		lineNo++
		if lineNo >= args.Offset && shown < args.Limit && !outputTruncated {
			if lineOpen {
				text = prefix[:]
				widthClipped = true
			} else {
				text = bytes.TrimSuffix(bytes.TrimSuffix(text, []byte("\n")), []byte("\r"))
				if len(text) > MaxReadFileLineBytes {
					text = text[:MaxReadFileLineBytes]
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
		if shown >= args.Limit && !lineOpen && bytesRead+int64(buffered.Buffered()) < MaxReadFileScanBytes {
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
		if !done && bytesRead >= MaxReadFileScanBytes {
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
		return min(len(head), MaxReadFileLineBytes) + 8 + footer
	}
	average := (bytes.LastIndexByte(head, '\n') + 1) / lines
	body := min(int64(average)*int64(limit), size, MaxReadFileOutputBytes)
	numbers := min(int(body)/average+1, limit) * 7
	return min(int(body)+numbers, MaxReadFileOutputBytes) + footer
}
