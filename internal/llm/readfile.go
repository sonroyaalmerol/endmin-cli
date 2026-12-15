package llm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
)

const (
	ReadFileToolName = "read_file"

	maxReadFileScanBytes   = 32 << 20
	maxReadFileOutputBytes = 48 << 10
	maxReadFileLineBytes   = 2000
	maxReadFileLimit       = 5000
	defaultReadFileLimit   = 2000
)

var ReadFileArgKeys = []string{"path", "offset", "limit"}

var ReadFileRequiredKeys = []string{"path"}

type readFileArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

func readFileTool(w workspace) Tool {
	return Tool{
		Name:        ReadFileToolName,
		Description: "Read a file inside the workspace with line numbers. Prefer this over cat, head, tail, sed -n and python for reading files. Streams any offset, clips each line at 2000 bytes, caps output at 48 KiB and ends with a lines and bytes footer.",
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"type":"string"},"offset":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1,"maximum":5000}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed readFileArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if parsed.Offset < 1 {
				parsed.Offset = 1
			}
			if parsed.Limit < 1 {
				parsed.Limit = defaultReadFileLimit
			}
			parsed.Limit = min(parsed.Limit, maxReadFileLimit)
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
			text, readErr := readFileContent(file, info.Size(), parsed)
			closeErr := file.Close()
			if readErr != nil {
				return "", readErr
			}
			if closeErr != nil {
				return "", closeErr
			}
			return text, nil
		},
	}
}

func readFileContent(reader io.Reader, size int64, args readFileArgs) (string, error) {
	buffered := bufio.NewReaderSize(reader, 64<<10)
	head, err := buffered.Peek(8 << 10)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return "", err
	}
	if isBinary(head) {
		return "", errors.New("the file is binary")
	}
	budget := newByteBudget(maxReadFileOutputBytes)
	lineNo := 0
	bytesRead := int64(0)
	shown := 0
	firstShown := 0
	lastShown := 0
	shownBytes := 0
	widthClipped := false
	outputTruncated := false
	scanTruncated := false
	line := make([]byte, 0, 256)
	lineLong := false
	lineOpen := false
	flush := func() {
		lineNo++
		display := line
		if lineLong {
			widthClipped = true
		}
		if lineNo >= args.Offset && shown < args.Limit && !outputTruncated {
			text := strings.TrimSuffix(string(display), "\n")
			text = strings.TrimSuffix(text, "\r")
			prefix := fmt.Sprintf("%6d\t", lineNo)
			if budget.Write(prefix + text + "\n") {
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
		line = line[:0]
		lineLong = false
		lineOpen = false
	}
	done := false
	for !done {
		fragment, readErr := buffered.ReadSlice('\n')
		bytesRead += int64(len(fragment))
		pending := len(fragment) > 0
		if pending {
			lineOpen = true
		}
		if remaining := maxReadFileLineBytes - len(line); pending && remaining > 0 {
			if len(fragment) > remaining {
				line = append(line, fragment[:remaining]...)
				lineLong = true
			} else {
				line = append(line, fragment...)
			}
		} else if pending {
			lineLong = true
		}
		switch {
		case readErr == nil:
			flush()
		case errors.Is(readErr, bufio.ErrBufferFull):
		case errors.Is(readErr, io.EOF):
			if lineOpen {
				flush()
			}
			done = true
		default:
			return "", readErr
		}
		if !done && bytesRead >= maxReadFileScanBytes {
			if lineOpen {
				flush()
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
	body := strings.TrimSuffix(budget.String(), "\n")
	reason := "none"
	switch {
	case budget.Reason() == "bytes":
		reason = "bytes"
	case shown >= args.Limit && lineNo > lastShown:
		reason = "lines"
	case widthClipped:
		reason = "line-width"
	}
	total := strconv.Itoa(lineNo)
	if scanTruncated {
		total = "≥" + total
	}
	sizeShown := size
	if sizeShown < 0 {
		sizeShown = bytesRead
	}
	lineStart := firstShown
	if lineStart == 0 {
		lineStart = args.Offset
	}
	// An empty body has no line range to report; printing "5-0" would look like
	// a real, inverted range.
	span := strconv.Itoa(lineStart) + "-" + strconv.Itoa(lastShown)
	if lastShown < lineStart {
		span = "0"
	}
	footer := fmt.Sprintf("[lines %s of %s | bytes shown %d of %d | truncated: %s]", span, total, shownBytes, sizeShown, reason)
	if body == "" {
		return footer, nil
	}
	return body + "\n" + footer, nil
}
