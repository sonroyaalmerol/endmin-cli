package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

const (
	CheckBuild = "build"
	CheckTest  = "test"
	CheckLint  = "lint"
	CheckTrace = "trace"

	CheckSourceAuto    = "auto"
	CheckSourceProject = "project"

	CheckOverrideRel = ".endmin/checks.json"
	MaxChecks        = 32
	maxNameLength    = 80
)

var ErrCheckOverride = errors.New("checks: invalid project check override")

type Check struct {
	Name      string   `json:"name"`
	Argv      []string `json:"argv"`
	Kind      string   `json:"kind"`
	TimeoutMS int      `json:"timeoutMs,omitempty"`
	Source    string   `json:"source,omitempty"`
}

type overrideEntry struct {
	Name      string   `json:"name"`
	Argv      []string `json:"argv"`
	Kind      string   `json:"kind"`
	TimeoutMS int      `json:"timeoutMs"`
}

var (
	makeTargetRe  = regexp.MustCompile(`^([A-Za-z0-9_.-]+)\s*:(?:[^=:]|$)`)
	taskTargetRe  = regexp.MustCompile(`^\s{2}([A-Za-z0-9_.-]+)\s*:(?:\s|$)`)
	overrideKinds = []string{CheckBuild, CheckTest, CheckLint, CheckTrace}
)

func DetectChecks(root string) ([]Check, error) {
	if list, ok, err := loadOverride(root); ok || err != nil {
		return list, err
	}
	var list []Check
	add := func(check Check) {
		if len(list) >= MaxChecks || slices.ContainsFunc(list, func(c Check) bool { return c.Name == check.Name }) {
			return
		}
		check.Source = CheckSourceAuto
		list = append(list, check)
	}
	if exists(filepath.Join(root, "go.mod")) {
		add(Check{Name: "go-build", Argv: []string{"go", "build", "./..."}, Kind: CheckBuild, TimeoutMS: 300000})
		add(Check{Name: "go-vet", Argv: []string{"go", "vet", "./..."}, Kind: CheckLint, TimeoutMS: 300000})
		add(Check{Name: "go-test", Argv: []string{"go", "test", "-json", "-count=1", "./..."}, Kind: CheckTest, TimeoutMS: 600000})
	}
	for _, check := range packageChecks(root) {
		add(check)
	}
	if exists(filepath.Join(root, "Cargo.toml")) {
		add(Check{Name: "cargo-build", Argv: []string{"cargo", "build"}, Kind: CheckBuild, TimeoutMS: 600000})
		add(Check{Name: "cargo-test", Argv: []string{"cargo", "test"}, Kind: CheckTest, TimeoutMS: 600000})
	}
	for _, check := range makeChecks(filepath.Join(root, "Makefile")) {
		add(check)
	}
	for _, check := range taskChecks(filepath.Join(root, "Taskfile.yml")) {
		add(check)
	}
	return list, nil
}

func packageChecks(root string) []Check {
	data, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		return nil
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return nil
	}
	kinds := map[string]string{CheckBuild: CheckBuild, CheckTest: CheckTest, CheckLint: CheckLint, "typecheck": CheckBuild}
	var out []Check
	for _, script := range []string{CheckBuild, CheckTest, CheckLint, "typecheck"} {
		if strings.TrimSpace(pkg.Scripts[script]) == "" {
			continue
		}
		out = append(out, Check{Name: "npm-" + script, Argv: []string{"npm", "run", script}, Kind: kinds[script], TimeoutMS: 600000})
	}
	return out
}

func makeChecks(path string) []Check {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []Check
	for line := range strings.SplitSeq(string(data), "\n") {
		match := makeTargetRe.FindStringSubmatch(line)
		if len(match) != 2 {
			continue
		}
		switch match[1] {
		case CheckBuild, CheckTest, CheckLint:
			out = append(out, Check{Name: "make-" + match[1], Argv: []string{"make", match[1]}, Kind: match[1], TimeoutMS: 600000})
		}
	}
	return out
}

func taskChecks(path string) []Check {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []Check
	for line := range strings.SplitSeq(string(data), "\n") {
		match := taskTargetRe.FindStringSubmatch(line)
		if len(match) != 2 {
			continue
		}
		switch match[1] {
		case CheckBuild, CheckTest, CheckLint:
			out = append(out, Check{Name: "task-" + match[1], Argv: []string{"task", match[1]}, Kind: match[1], TimeoutMS: 600000})
		}
	}
	return out
}

func loadOverride(root string) ([]Check, bool, error) {
	path := filepath.Join(root, CheckOverrideRel)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, true, fmt.Errorf("%w: %v", ErrCheckOverride, err)
	}
	var entries []overrideEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, true, fmt.Errorf("%w: %v", ErrCheckOverride, err)
	}
	if len(entries) == 0 || len(entries) > MaxChecks {
		return nil, true, fmt.Errorf("%w: want 1 to %d checks", ErrCheckOverride, MaxChecks)
	}
	list := make([]Check, 0, len(entries))
	names := make(map[string]bool, len(entries))
	for _, entry := range entries {
		name := strings.TrimSpace(entry.Name)
		if name == "" || len(name) > maxNameLength {
			return nil, true, fmt.Errorf("%w: a check needs a name of at most %d characters", ErrCheckOverride, maxNameLength)
		}
		if names[name] {
			return nil, true, fmt.Errorf("%w: duplicate check name %q", ErrCheckOverride, name)
		}
		names[name] = true
		if len(entry.Argv) == 0 || strings.TrimSpace(entry.Argv[0]) == "" {
			return nil, true, fmt.Errorf("%w: %s needs an argv with a command", ErrCheckOverride, name)
		}
		kind := strings.TrimSpace(entry.Kind)
		if kind == "" {
			kind = CheckBuild
		}
		if !slices.Contains(overrideKinds, kind) {
			return nil, true, fmt.Errorf("%w: %s has an unknown kind %q", ErrCheckOverride, name, entry.Kind)
		}
		timeout := max(entry.TimeoutMS, 0)
		list = append(list, Check{Name: name, Argv: slices.Clone(entry.Argv), Kind: kind, TimeoutMS: timeout, Source: CheckSourceProject})
	}
	return list, true, nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// SelectChecks picks checks by name. A name no check has may also be a kind
// (build, test, lint) or the last part of names like go-vet, so a model's
// "build" or "vet" runs what it means.
func SelectChecks(list []Check, names []string) ([]Check, error) {
	if len(names) == 0 {
		return list, nil
	}
	picked := make([]bool, len(list))
	var missing []string
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if i := slices.IndexFunc(list, func(c Check) bool { return c.Name == name }); i >= 0 {
			picked[i] = true
			continue
		}
		found := false
		for i, check := range list {
			if check.Kind == name || strings.HasSuffix(check.Name, "-"+name) {
				picked[i] = true
				found = true
			}
		}
		if !found && !slices.Contains(missing, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return nil, fmt.Errorf("%w: %s", ErrUnknownCheck, strings.Join(missing, ", "))
	}
	var out []Check
	for i, check := range list {
		if picked[i] {
			out = append(out, check)
		}
	}
	return out, nil
}

var ErrUnknownCheck = errors.New("checks: unknown check name")

func CheckNames(list []Check) []string {
	names := make([]string, 0, len(list))
	for _, check := range list {
		names = append(names, check.Name)
	}
	return names
}

func HasProject(list []Check) bool {
	return slices.ContainsFunc(list, func(check Check) bool { return check.Source == CheckSourceProject })
}

func DescribeChecks(list []Check) string {
	if len(list) == 0 {
		return "No build, test or lint checks were detected here."
	}
	lines := make([]string, 0, len(list))
	for _, check := range list {
		lines = append(lines, fmt.Sprintf("%s [%s] %s", check.Name, check.Kind, strings.Join(check.Argv, " ")))
	}
	return strings.Join(lines, "\n")
}

type Diag struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Col  int    `json:"col,omitempty"`
	Msg  string `json:"msg"`
}

var diagRe = regexp.MustCompile(`^(\S+?):(\d+):(\d+)?:? (.+)$`)

func ParseDiags(text, root string) []Diag {
	var out []Diag
	seen := make(map[string]bool)
	for line := range strings.SplitSeq(text, "\n") {
		match := diagRe.FindStringSubmatch(strings.TrimSpace(line))
		if len(match) != 5 {
			continue
		}
		file := match[1]
		if !strings.Contains(file, "/") && !strings.Contains(filepathBase(file), ".") {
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
		diag := Diag{File: relPath(root, file), Line: number, Col: col, Msg: strings.TrimSpace(match[4])}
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

func filepathBase(path string) string {
	if index := strings.LastIndexByte(path, '/'); index >= 0 {
		return path[index+1:]
	}
	return path
}
