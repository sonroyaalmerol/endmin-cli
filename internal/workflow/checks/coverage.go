package checks

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	slashpath "path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/scratch"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

type CoverageDecl struct {
	ID      string `json:"id"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	EndLine int    `json:"endLine,omitempty"`
}

type DiffCoverageResult struct {
	CoveredLines   []string       `json:"coveredLines,omitempty"`
	UncoveredLines []string       `json:"uncoveredLines,omitempty"`
	UncoveredDecls []CoverageDecl `json:"uncoveredDecls,omitempty"`
}

type coverageBlock struct {
	file  string
	start int
	end   int
	count int
}

type coverageLine struct {
	file string
	line int
}

var coverageProfileRe = regexp.MustCompile(`^(.+):(\d+)\.(\d+),(\d+)\.(\d+)\s+(\d+)\s+(\d+)$`)

func ConsumeCoverage(report *Report) string {
	if report == nil {
		return ""
	}
	var parts []string
	for i := range report.Results {
		path := report.Results[i].Coverage
		if path == "" {
			continue
		}
		report.Results[i].Coverage = ""
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := os.Remove(path + ".data"); err != nil && !errors.Is(err, os.ErrNotExist) {
			continue
		}
		profile := string(data)
		if result := &report.Results[i]; result.Dir != "" || !projectcheck.IsGoTest(result.Argv) {
			profile = workspaceProfile(report.Cwd, result.Dir, profile)
		}
		parts = append(parts, strings.TrimRight(profile, "\n"))
	}
	return strings.Join(parts, "\n")
}

// workspaceProfile rewrites a nested Go profile or an LCOV report as Go profile
// lines whose files start with "./" and are relative to the workspace.
func workspaceProfile(root, dir, profile string) string {
	project := filepath.Join(root, filepath.FromSlash(dir))
	blocks, module := parseLCOV(profile), ""
	if len(blocks) == 0 {
		blocks, module = parseCoverage(profile), checksModulePath(project)
	}
	var out base.TextBuffer
	for _, block := range blocks {
		file := block.file
		if module != "" || filepath.IsAbs(file) {
			file = coverageFile(project, module, file)
		}
		if file == "" || !filepath.IsLocal(filepath.FromSlash(file)) {
			continue
		}
		out.Addf("./%s:%d.1,%d.1 1 %d\n", slashpath.Join(dir, filepath.ToSlash(file)), block.start, block.end, block.count)
	}
	return out.String()
}

func parseLCOV(report string) []coverageBlock {
	var out []coverageBlock
	file := ""
	for line := range strings.Lines(report) {
		line = strings.TrimSpace(line)
		if name, ok := strings.CutPrefix(line, "SF:"); ok {
			file = name
			continue
		}
		data, ok := strings.CutPrefix(line, "DA:")
		if !ok || file == "" {
			continue
		}
		fields := strings.Split(data, ",")
		if len(fields) < 2 {
			continue
		}
		number, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		count, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		out = append(out, coverageBlock{file: file, start: number, end: number, count: count})
	}
	return out
}

func DiffCoverage(profile, diff string, graph *codegraph.Graph) DiffCoverageResult {
	result := DiffCoverageResult{}
	if graph == nil || graph.Root == "" {
		return result
	}
	changed := changedLines(diff)
	if len(changed) == 0 {
		return result
	}
	module := checksModulePath(graph.Root)
	covered := map[string]map[int]bool{}
	uncovered := map[string]map[int]bool{}
	for _, block := range parseCoverage(profile) {
		file := coverageFile(graph.Root, module, block.file)
		lines, ok := changed[file]
		if !ok {
			continue
		}
		for line := block.start; line <= block.end; line++ {
			if !lines[line] {
				continue
			}
			if block.count > 0 {
				if covered[file] == nil {
					covered[file] = map[int]bool{}
				}
				covered[file][line] = true
				continue
			}
			if uncovered[file] == nil {
				uncovered[file] = map[int]bool{}
			}
			uncovered[file][line] = true
		}
	}
	for file, lines := range uncovered {
		for line := range covered[file] {
			delete(lines, line)
		}
	}
	result.CoveredLines = formatCoverageLines(covered)
	result.UncoveredLines = formatCoverageLines(uncovered)
	result.UncoveredDecls = uncoveredDecls(graph, uncovered)
	return result
}

func parseCoverage(profile string) []coverageBlock {
	var out []coverageBlock
	for line := range strings.SplitSeq(profile, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "mode:") {
			continue
		}
		match := coverageProfileRe.FindStringSubmatch(line)
		if len(match) != 8 {
			continue
		}
		start, err := strconv.Atoi(match[2])
		if err != nil {
			continue
		}
		end, err := strconv.Atoi(match[4])
		if err != nil || end < start {
			continue
		}
		count, err := strconv.Atoi(match[7])
		if err != nil {
			continue
		}
		out = append(out, coverageBlock{file: match[1], start: start, end: end, count: count})
	}
	return out
}

func checksModulePath(root string) string {
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "module" {
			return strings.Trim(fields[1], `"`)
		}
	}
	return ""
}

func coverageFile(root, module, file string) string {
	clean := filepath.ToSlash(strings.TrimSpace(file))
	if relative, ok := strings.CutPrefix(clean, "./"); ok {
		return relative
	}
	if module != "" && strings.HasPrefix(clean, module+"/") {
		clean = strings.TrimPrefix(clean, module+"/")
	} else if filepath.IsAbs(clean) {
		rel, err := filepath.Rel(root, filepath.FromSlash(clean))
		if err != nil || strings.HasPrefix(rel, "..") {
			return ""
		}
		clean = filepath.ToSlash(rel)
	} else if module == "" {
		return ""
	} else {
		return ""
	}
	return strings.TrimPrefix(clean, "./")
}

func changedLines(diff string) map[string]map[int]bool {
	out := map[string]map[int]bool{}
	file := ""
	for line := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "+++ b/"):
			file = strings.TrimSpace(strings.TrimPrefix(line, "+++ b/"))
		case strings.HasPrefix(line, "+++ /dev/null"):
			file = ""
		case strings.HasPrefix(line, "@@ "):
			if file == "" {
				continue
			}
			start, count, ok := coverageHunk(line)
			if !ok {
				continue
			}
			if out[file] == nil {
				out[file] = map[int]bool{}
			}
			end := start + count - 1
			if count == 0 {
				end = start
			}
			for changed := start; changed <= end; changed++ {
				out[file][changed] = true
			}
		}
	}
	return out
}

func coverageHunk(line string) (int, int, bool) {
	_, after, ok := strings.Cut(line, "+")
	if !ok {
		return 0, 0, false
	}
	rest := after
	if space := strings.IndexByte(rest, ' '); space >= 0 {
		rest = rest[:space]
	}
	count := 1
	if comma := strings.IndexByte(rest, ','); comma >= 0 {
		parsed, err := strconv.Atoi(rest[comma+1:])
		if err != nil {
			return 0, 0, false
		}
		count = parsed
		rest = rest[:comma]
	}
	start, err := strconv.Atoi(rest)
	if err != nil {
		return 0, 0, false
	}
	return start, count, true
}

func formatCoverageLines(lines map[string]map[int]bool) []string {
	var out []coverageLine
	for file, set := range lines {
		for line := range set {
			out = append(out, coverageLine{file: file, line: line})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].file != out[j].file {
			return out[i].file < out[j].file
		}
		return out[i].line < out[j].line
	})
	formatted := make([]string, 0, len(out))
	for _, item := range out {
		formatted = append(formatted, item.file+":"+strconv.Itoa(item.line))
	}
	return formatted
}

func uncoveredDecls(graph *codegraph.Graph, uncovered map[string]map[int]bool) []CoverageDecl {
	var out []CoverageDecl
	for _, decl := range graph.Decls {
		lines, ok := uncovered[decl.File]
		if !ok {
			continue
		}
		hit := false
		for line := decl.Line; line <= decl.EndLine; line++ {
			if lines[line] {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		out = append(out, CoverageDecl{ID: decl.ID, File: decl.File, Line: decl.Line, EndLine: decl.EndLine})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Line < out[j].Line
	})
	return out
}

const (
	DeltaNew       = "new"
	DeltaExisting  = "pre-existing"
	rerunCap       = 8
	rerunTimeoutMS = 300000
)

type Failure struct {
	Pkg   string `json:"pkg,omitempty"`
	Key   string `json:"key"`
	Check string `json:"check"`
	Name  string `json:"name,omitempty"`
	File  string `json:"file,omitempty"`
	Line  int    `json:"line,omitempty"`
	Msg   string `json:"msg,omitempty"`
}

type Delta struct {
	New         []Failure `json:"new,omitempty"`
	PreExisting []Failure `json:"preExisting,omitempty"`
	Unknown     []Failure `json:"unknown,omitempty"`
	Fixed       []Failure `json:"fixed,omitempty"`
	Flaky       []string  `json:"flaky,omitempty"`
}

func Compare(baseline, current Report) Delta {
	// Compare valid checks even if another runner could not start.
	if slices.ContainsFunc(baseline.Results, Result.Incomplete) {
		baseline.Results = slices.DeleteFunc(slices.Clone(baseline.Results), Result.Incomplete)
	}
	before := failures(baseline)
	executed := executedKeys(baseline)
	after := failures(current)
	delta := Delta{}
	for _, failure := range after {
		if _, ok := before[failure.Key]; ok {
			delta.PreExisting = append(delta.PreExisting, failure)
			continue
		}
		if !ranInBaseline(executed, failure) {
			delta.Unknown = append(delta.Unknown, failure)
			continue
		}
		delta.New = append(delta.New, failure)
	}
	for _, failure := range before {
		if _, ok := after[failure.Key]; !ok {
			delta.Fixed = append(delta.Fixed, failure)
		}
	}
	sortFailures(delta.New, current)
	sortFailures(delta.PreExisting, current)
	sortFailures(delta.Unknown, current)
	sortFailures(delta.Fixed, baseline)
	return delta
}

func sortFailures(list []Failure, report Report) {
	order := make(map[string]int, len(report.Results))
	for i, result := range report.Results {
		order[result.Name] = i
	}
	sort.SliceStable(list, func(i, j int) bool {
		left, lok := order[list[i].Check]
		right, rok := order[list[j].Check]
		if lok && rok && left != right {
			return left < right
		}
		return list[i].Key < list[j].Key
	})
}

func ConfirmFlaky(ctx context.Context, root string, env []string, delta Delta, current Report) Delta {
	if len(delta.New) == 0 {
		return delta
	}
	checksBy := make(map[string]Result, len(current.Results))
	for _, result := range current.Results {
		checksBy[result.Name] = result
	}
	remaining := make([]Failure, 0, len(delta.New))
	confirmed := 0
	for _, failure := range delta.New {
		result, ok := checksBy[failure.Check]
		if !ok || failure.Name == "" || result.Kind != CheckTest || result.Dir != "" || !projectcheck.IsGoTest(result.Argv) || confirmed >= rerunCap {
			remaining = append(remaining, failure)
			continue
		}
		confirmed++
		if rerunPasses(ctx, root, env, result, failure) {
			delta.Flaky = append(delta.Flaky, failure.Name)
			continue
		}
		remaining = append(remaining, failure)
	}
	delta.New = remaining
	return delta
}

// Narrow the built-in whole-module check to the failed package. Preserve
// custom commands and any package selection the original check made.
func rerunArgs(root string, result Result, failure Failure) []string {
	argv := slices.Clone(result.Argv)
	if result.Source == CheckSourceAuto {
		argv = slices.DeleteFunc(argv, func(arg string) bool { return strings.HasPrefix(arg, "-coverprofile=") })
		if at := slices.Index(argv, "./..."); at >= 0 {
			module := checksModulePath(root)
			pkg := failure.Pkg
			if module != "" && pkg == module {
				argv[at] = "."
			} else if rel, ok := strings.CutPrefix(pkg, module+"/"); module != "" && ok && fs.ValidPath(rel) && !strings.ContainsAny(rel, "\\:") && !strings.Contains(rel, "...") {
				argv[at] = "./" + rel
			}
		}
	}
	// Go matches each slash-separated component of a subtest separately.
	parts := strings.Split(failure.Name, "/")
	for i, part := range parts {
		parts[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	return append(argv, "-run", strings.Join(parts, "/"))
}

func rerunPasses(ctx context.Context, root string, env []string, result Result, failure Failure) bool {
	argv := rerunArgs(root, result, failure)
	timeout := time.Duration(rerunTimeoutMS) * time.Millisecond
	env, checkTmp, tempErr := scratch.CheckTemp(env)
	if tempErr != nil {
		slog.Warn("checks: make a temporary directory", "error", tempErr)
	}
	raw, err := process.RunCommand(ctx, root, argv, env, timeout, DefaultCheckCap)
	if closeErr := checkTmp.Close(); closeErr != nil {
		return false
	}
	if err != nil || raw.Code != 0 || raw.TimedOut || raw.ContextErr != nil || raw.Dropped {
		return false
	}
	// A skipped or absent test also exits zero. Only a positive result
	// from the original package can clear a new failure.
	for _, test := range projectcheck.ParseTests(raw.Stdout) {
		if test.Name == failure.Name && test.Pkg == failure.Pkg {
			return test.Action == "pass"
		}
	}
	return false
}

func executedKeys(report Report) map[string]bool {
	out := make(map[string]bool)
	for _, result := range report.Results {
		out[result.Name] = true
		for _, test := range result.Tests {
			out[result.Name+"/"+test.Pkg+"/"+test.Name] = true
		}
	}
	return out
}

func ranInBaseline(executed map[string]bool, failure Failure) bool {
	if failure.Name != "" {
		return executed[failure.Key]
	}
	return executed[failure.Check]
}

func failures(report Report) map[string]Failure {
	out := make(map[string]Failure)
	for _, result := range report.Results {
		if result.Passed {
			continue
		}
		local := make([]Failure, 0, len(result.Tests)+len(result.Diags))
		for _, test := range result.Tests {
			if test.Action != "fail" {
				continue
			}
			local = append(local, Failure{
				Key:   result.Name + "/" + test.Pkg + "/" + test.Name,
				Pkg:   test.Pkg,
				Check: result.Name,
				Name:  test.Name,
				Msg:   firstLine(test.Output),
			})
		}
		for _, diag := range result.Diags {
			local = append(local, Failure{
				Key:   result.Name + "/" + diag.File + ":" + strconv.Itoa(diag.Line) + ":" + diag.Msg,
				Check: result.Name,
				File:  diag.File,
				Line:  diag.Line,
				Msg:   diag.Msg,
			})
		}
		if len(local) == 0 {
			message := result.Error
			if message == "" {
				message = fmt.Sprintf("exit code %d", result.Code)
			}
			local = append(local, Failure{Key: result.Name, Check: result.Name, Msg: message})
		}
		for _, failure := range local {
			out[failure.Key] = failure
		}
	}
	return out
}

// firstLine skips empty and test-runner lines and trims each line, unlike
// base.FirstLine.
func firstLine(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "=== RUN") || strings.HasPrefix(line, "--- FAIL") {
			continue
		}
		return line
	}
	return ""
}

func (d Delta) Summary() string {
	lines := []string{fmt.Sprintf("new=%d preExisting=%d unknown=%d fixed=%d flaky=%d", len(d.New), len(d.PreExisting), len(d.Unknown), len(d.Fixed), len(d.Flaky))}
	for _, failure := range d.New {
		lines = append(lines, "new "+DescribeFailure(failure))
	}
	for _, failure := range d.Unknown {
		lines = append(lines, "unknown "+DescribeFailure(failure))
	}
	for _, failure := range d.Fixed {
		lines = append(lines, "fixed "+DescribeFailure(failure))
	}
	for _, name := range d.Flaky {
		lines = append(lines, "flaky "+name)
	}
	return strings.Join(lines, "\n")
}

func DescribeFailure(failure Failure) string {
	if failure.Name != "" {
		return failure.Check + "/" + failure.Name
	}
	if failure.File != "" {
		return failure.Check + "/" + failure.File + ":" + strconv.Itoa(failure.Line) + " " + failure.Msg
	}
	return failure.Check + " " + failure.Msg
}
