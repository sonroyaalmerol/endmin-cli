package projectcheck

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
)

const MaxCheckEntries = 200

type TestResult struct {
	Pkg     string  `json:"pkg,omitempty"`
	Name    string  `json:"name"`
	Action  string  `json:"action"`
	Elapsed float64 `json:"elapsed,omitempty"`
	Output  string  `json:"output,omitempty"`
}

type Frame struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Test string `json:"test,omitempty"`
}

type testEvent struct {
	Action  string  `json:"Action"`
	Package string  `json:"Package"`
	Test    string  `json:"Test"`
	Elapsed float64 `json:"Elapsed"`
	Output  string  `json:"Output"`
}

var (
	goFrameRe    = regexp.MustCompile(`^\s+(/\S+\.go):(\d+)`)
	goTestPosRe  = regexp.MustCompile(`^\s+(\S+\.go):(\d+):`)
	traceFrameRe = regexp.MustCompile(`^\s*(\S+\.go):(\d+)(?::\d+)?(?:\s|$)`)
	goFailRe     = regexp.MustCompile(`^--- FAIL: (\S+)`)
	goRunRe      = regexp.MustCompile(`^=== RUN\s+(\S+)`)
)

func ParseTests(stream string) []TestResult {
	type parsed struct {
		TestResult
		output []byte
	}
	results := make(map[string]*parsed)
	var order []string
	decoder := json.NewDecoder(strings.NewReader(stream))
	for {
		var event testEvent
		if err := decoder.Decode(&event); err != nil {
			break
		}
		if event.Test == "" {
			continue
		}
		key := event.Package + "\x00" + event.Test
		result, ok := results[key]
		if !ok {
			result = &parsed{TestResult: TestResult{Pkg: event.Package, Name: event.Test}}
			results[key] = result
			order = append(order, key)
		}
		switch event.Action {
		case "output":
			result.output = append(result.output, event.Output...)
		case "pass", "fail", "skip":
			result.Action = event.Action
			result.Elapsed = event.Elapsed
		}
	}
	out := make([]TestResult, 0, len(order))
	for _, key := range order {
		result := results[key]
		result.Output = borrow.Own(result.output)
		out = append(out, result.TestResult)
	}
	return out
}

func ParseFrames(stream, root string) []Frame {
	var frames []Frame
	seen := make(map[string]bool)
	decoder := json.NewDecoder(strings.NewReader(stream))
	test := ""
	record := func(file string, line int) {
		key := file + ":" + strconv.Itoa(line) + ":" + test
		if seen[key] {
			return
		}
		seen[key] = true
		frames = append(frames, Frame{File: relPath(root, file), Line: line, Test: test})
	}
	for {
		var event testEvent
		if err := decoder.Decode(&event); err != nil {
			break
		}
		if event.Test != "" {
			test = event.Test
		}
		if event.Action != "output" {
			continue
		}
		for line := range strings.SplitSeq(event.Output, "\n") {
			if match := goFrameRe.FindStringSubmatch(line); match != nil {
				number, err := strconv.Atoi(match[2])
				if err == nil && number > 0 {
					record(match[1], number)
				}
				continue
			}
			if match := goTestPosRe.FindStringSubmatch(line); match != nil {
				number, err := strconv.Atoi(match[2])
				if err == nil && number > 0 {
					record(match[1], number)
				}
				continue
			}
			if match := goFailRe.FindStringSubmatch(line); match != nil {
				test = match[1]
				continue
			}
			if match := goRunRe.FindStringSubmatch(line); match != nil {
				test = match[1]
			}
		}
	}
	if len(frames) > MaxCheckEntries {
		frames = frames[:MaxCheckEntries]
	}
	return frames
}

func ParseTraceFrames(stream, root string) []Frame {
	var frames []Frame
	seen := make(map[string]bool)
	for line := range strings.SplitSeq(stream, "\n") {
		match := traceFrameRe.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		number, err := strconv.Atoi(match[2])
		if err != nil || number <= 0 {
			continue
		}
		file := relPath(root, match[1])
		if strings.TrimSpace(file) == "" {
			continue
		}
		key := file + ":" + strconv.Itoa(number)
		if seen[key] {
			continue
		}
		seen[key] = true
		frames = append(frames, Frame{File: file, Line: number})
		if len(frames) >= MaxCheckEntries {
			break
		}
	}
	return frames
}

func relPath(root, file string) string {
	clean := strings.TrimSpace(file)
	if root == "" {
		return strings.TrimPrefix(clean, "./")
	}
	trimmed := strings.TrimPrefix(clean, root+"/")
	trimmed = strings.TrimPrefix(trimmed, "./")
	return trimmed
}

type Diagnostic struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Col  int    `json:"col,omitempty"`
	Msg  string `json:"msg"`
}

var diagRe = regexp.MustCompile(`^(\S+?):(\d+):(\d+)?:? (.+)$`)

func ParseDiags(text, root string) []Diagnostic {
	var out []Diagnostic
	seen := make(map[string]bool)
	for line := range strings.SplitSeq(text, "\n") {
		match := diagRe.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}
		file := match[1]
		if !strings.ContainsAny(file, "/.") {
			continue
		}
		number, err := strconv.Atoi(match[2])
		if err != nil || number <= 0 {
			continue
		}
		col := 0
		if match[3] != "" {
			if parsed, err := strconv.Atoi(match[3]); err == nil {
				col = parsed
			}
		}
		diag := Diagnostic{File: relPath(root, file), Line: number, Col: col, Msg: strings.TrimSpace(match[4])}
		key := diag.File + ":" + strconv.Itoa(diag.Line) + ":" + diag.Msg
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, diag)
		if len(out) >= MaxCheckEntries {
			break
		}
	}
	return out
}
