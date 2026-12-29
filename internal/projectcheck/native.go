package projectcheck

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/programs"
)

const (
	checkParallel = 4
	cargoJobsVar  = "CARGO_BUILD_JOBS"
)

var (
	memoryJobLimit = memory.JobLimit
	cpuCount       = runtime.NumCPU
)

func ParallelJobs() int {
	limit := min(checkParallel, cpuCount())
	if jobs := memoryJobLimit(); jobs > 0 {
		return min(jobs, limit)
	}
	return limit
}

func TestCommand(argv, env []string) []string {
	if len(argv) == 0 {
		return argv
	}
	if IsGoTest(argv) && !hasParallelFlag(argv) && !memory.HasGoParallel(environ(env)) {
		return slices.Insert(slices.Clone(argv), 2, "-p="+strconv.Itoa(ParallelJobs()))
	}
	switch argv[0] {
	case "pytest":
		return append(slices.Clone(argv), "-v", "--color=no")
	case "node":
		if len(argv) > 1 && argv[1] == "--test" {
			return slices.Insert(slices.Clone(argv), 2, nodeReporter)
		}
	}
	return argv
}

func IsGoTest(argv []string) bool {
	return len(argv) > 1 && filepath.Base(argv[0]) == RunnerGo && argv[1] == KindTest
}

func hasParallelFlag(argv []string) bool {
	for _, arg := range argv[2:] {
		switch {
		case arg == "--":
			return false
		case arg == "-p", arg == "--p", strings.HasPrefix(arg, "-p="), strings.HasPrefix(arg, "--p="):
			return true
		}
	}
	return false
}

func CommandEnv(argv, env []string) []string {
	if len(argv) == 0 || filepath.Base(argv[0]) != RunnerCargo || hasCargoJobsFlag(argv) {
		return env
	}
	base := environ(env)
	if jobs, _ := memory.LookupEnv(base, cargoJobsVar); jobs != "" {
		return env
	}
	return append(slices.Clone(base), cargoJobsVar+"="+strconv.Itoa(ParallelJobs()))
}

func environ(env []string) []string {
	if env == nil {
		return os.Environ()
	}
	return env
}

func hasCargoJobsFlag(argv []string) bool {
	for _, arg := range argv[1:] {
		switch {
		case arg == "--":
			return false
		case arg == "--jobs", strings.HasPrefix(arg, "-j"), strings.HasPrefix(arg, "--jobs="):
			return true
		}
	}
	return false
}

const (
	nodeUsageError   = 9
	pytestUsageError = 4
)

// CoverageCommand adds coverage written to profile to a test command, with the
// environment it needs. It returns nil for a runner without coverage support.
func CoverageCommand(argv []string, profile string) (command, env []string) {
	if len(argv) == 0 {
		return nil, nil
	}
	switch {
	case IsGoTest(argv):
		return append(slices.Clone(argv), "-covermode=atomic", "-coverprofile="+profile), nil
	case argv[0] == "pytest":
		return append(slices.Clone(argv), "--cov", "--cov-report=lcov:"+profile), []string{"COVERAGE_FILE=" + profile + ".data"}
	case argv[0] == "node" && len(argv) > 2 && argv[2] == nodeReporter:
		return slices.Insert(slices.Clone(argv), 3, "--experimental-test-coverage", "--test-reporter-destination=stdout", "--test-reporter=lcov", "--test-reporter-destination="+profile), nil
	case argv[0] == RunnerCargo && len(argv) > 1 && argv[1] == KindTest && programs.Locate(cargoLLVMCov):
		return slices.Concat([]string{RunnerCargo, "llvm-cov", KindTest, "--lcov", "--output-path=" + profile}, argv[2:]), []string{"CARGO_LLVM_COV_SETUP=no"}
	}
	return nil, nil
}

const cargoLLVMCov = "cargo-llvm-cov"

// CoverageRefused says the runner rejected the coverage flags, before any test
// ran: an old Node, pytest without pytest-cov, or cargo without LLVM's tools.
func CoverageRefused(argv []string, code int, text string) bool {
	switch argv[0] {
	case RunnerPytest:
		return code == pytestUsageError
	case RunnerNode:
		return code == nodeUsageError
	case RunnerCargo:
		return code != 0 && len(NativeTests(RunnerCargo, text)) == 0
	}
	return false
}

const nodeReporter = "--test-reporter=tap"

var (
	pytestCase = regexp.MustCompile(`^(.+\.py::.+?) (PASSED|FAILED|SKIPPED|XFAIL|XPASS|ERROR)(?:\s|$)`)
	rustCase   = regexp.MustCompile(`^test (.+) \.\.\. (ok|FAILED|ignored)(?:,.*)?$`)
	tapCase    = regexp.MustCompile(`^(not ok|ok) [0-9]+ - (.+)$`)
	// A summary such as "2 skipped, 1 xfailed in 0.01s", where nothing passed.
	pytestSkipped = regexp.MustCompile(`^=* ?[0-9]+ (?:skipped|xfailed|deselected|warnings?)(?:, [0-9]+ (?:skipped|xfailed|deselected|warnings?))* in [0-9]`)
	unitCase      = regexp.MustCompile(`^(.+ \(.+\)) \.\.\. (ok|FAIL|ERROR|skipped|expected failure)(?: |$)`)
)

func NativeTests(runner, text string) []TestResult {
	var tests []TestResult
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		var name, status string
		switch runner {
		case "pytest":
			if m := pytestCase.FindStringSubmatch(line); m != nil {
				name, status = m[1], m[2]
			}
		case "cargo":
			if m := rustCase.FindStringSubmatch(line); m != nil {
				name, status = m[1], m[2]
			}
		case "python", "python3":
			if m := unitCase.FindStringSubmatch(line); m != nil {
				name, status = m[1], m[2]
			}
		case "node", "npm", "pnpm", "yarn", "bun":
			if m := tapCase.FindStringSubmatch(line); m != nil {
				name, status = m[2], m[1]
				if i := strings.Index(name, " # "); i >= 0 && (strings.HasPrefix(name[i:], " # SKIP") || strings.HasPrefix(name[i:], " # TODO")) {
					name, status = name[:i], "skipped"
				}
			} else if len(line) > 0 {
				mark, rest, _ := strings.Cut(line, " ")
				switch mark {
				case "✔", "✖", "﹣", "↓", "✓", "×":
					name, _, _ = strings.Cut(rest, " (")
					status = mark
				}
			}
		}
		if name == "" {
			continue
		}
		action := actionSkip
		switch status {
		case "ok", "PASSED", "XPASS", "✔", "✓":
			action = actionPass
		case "FAILED", "FAIL", "ERROR", "not ok", "✖", "×":
			action = ActionFail
		}
		tests = append(tests, TestResult{Name: name, Action: action})
	}
	return tests
}

func (r *Result) ReadNativeTests(runner, text string) {
	for _, test := range NativeTests(runner, text) {
		r.count(testEvent{Test: test.Name, Action: test.Action})
	}
	for i := range r.FailedTests {
		r.FailedTests[i].Runner = runner
	}
}

func EmptySuite(runner string, code int, text string) bool {
	if code == 5 && (runner == "pytest" || runner == "python" || runner == "python3") {
		return true
	}
	if code != 0 {
		return false
	}
	if tests := NativeTests(runner, text); len(tests) > 0 {
		return !slices.ContainsFunc(tests, func(test TestResult) bool { return test.Action != actionSkip })
	}
	zero := false
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "running ") && (strings.HasSuffix(line, " tests") || strings.HasSuffix(line, " test")):
			if line == "running 0 tests" {
				zero = true
			}
		case strings.HasPrefix(line, "test result: ok. "):
			if !strings.HasPrefix(line, "test result: ok. 0 passed;") {
				return false
			}
			zero = true
		case line == "# tests 0", line == "ℹ tests 0", line == "# pass 0", line == "ℹ pass 0", strings.HasPrefix(line, "No tests found"), strings.HasPrefix(line, "0 passing"), strings.HasPrefix(line, "Ran 0 tests in "):
			zero = true
		case runner == "pytest" && pytestSkipped.MatchString(line):
			zero = true
		}
	}
	return zero
}
