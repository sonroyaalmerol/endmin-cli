package workflow

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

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
	results := make(map[string]*TestResult)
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
			result = &TestResult{Pkg: event.Package, Name: event.Test}
			results[key] = result
			order = append(order, key)
		}
		switch event.Action {
		case "output":
			result.Output += event.Output
		case "pass", "fail", "skip":
			result.Action = event.Action
			result.Elapsed = event.Elapsed
		}
	}
	out := make([]TestResult, 0, len(order))
	for _, key := range order {
		out = append(out, *results[key])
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
			if match := goFrameRe.FindStringSubmatch(line); len(match) == 3 {
				number, err := strconv.Atoi(match[2])
				if err == nil && number > 0 {
					record(match[1], number)
				}
				continue
			}
			if match := goTestPosRe.FindStringSubmatch(line); len(match) == 3 {
				number, err := strconv.Atoi(match[2])
				if err == nil && number > 0 {
					record(match[1], number)
				}
				continue
			}
			if match := goFailRe.FindStringSubmatch(line); len(match) == 2 {
				test = match[1]
				continue
			}
			if match := goRunRe.FindStringSubmatch(line); len(match) == 2 {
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
		if len(match) != 3 {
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
