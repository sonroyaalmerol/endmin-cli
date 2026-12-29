package checks

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/scratch"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
)

const (
	MaxCheckEntries     = projectcheck.MaxCheckEntries
	MaxCheckTextBytes   = 32 << 10
	DefaultCheckCap     = 4 << 20
	DefaultCheckTimeout = 10 * time.Minute
)

type Options struct {
	MaxCheckMS int
	Coverage   bool
	Baseline   bool
	Env        []string
	CapBytes   int
}

type Result struct {
	Dir       string       `json:"dir,omitempty"`
	Name      string       `json:"name"`
	Kind      Kind         `json:"kind"`
	Source    Source       `json:"source,omitempty"`
	Argv      []string     `json:"argv"`
	Passed    bool         `json:"passed"`
	Code      int          `json:"code"`
	TimedOut  bool         `json:"timedOut,omitempty"`
	ElapsedMS int64        `json:"elapsedMs,omitempty"`
	Stdout    string       `json:"stdout,omitempty"`
	Stderr    string       `json:"stderr,omitempty"`
	Truncated bool         `json:"truncated,omitempty"`
	Error     string       `json:"error,omitempty"`
	Tests     []TestResult `json:"tests,omitempty"`
	Diags     []Diag       `json:"diags,omitempty"`
	Frames    []Frame      `json:"frames,omitempty"`
	Coverage  string       `json:"coverage,omitempty"`
}

type Report struct {
	Cwd     string   `json:"cwd,omitempty"`
	Results []Result `json:"results"`
}

// Incomplete reports cannot establish a baseline for a later check.
func (r Result) Incomplete() bool {
	return r.Error != "" || r.TimedOut || r.Code < 0
}

func (r Report) Passed() bool {
	for _, result := range r.Results {
		if !result.Passed {
			return false
		}
	}
	return true
}

func (r Report) Failed() []string {
	var out []string
	for _, result := range r.Results {
		if result.Passed {
			continue
		}
		out = append(out, result.Name)
		for _, test := range result.Tests {
			if test.Action == "fail" {
				out = append(out, result.Name+"/"+test.Name)
			}
		}
	}
	return out
}

func ReportNames(report Report) []string {
	names := make([]string, 0, len(report.Results))
	for _, result := range report.Results {
		names = append(names, result.Name)
	}
	return names
}

func (r Report) Counts() (passed, failed int) {
	for _, result := range r.Results {
		if result.Passed {
			passed++
		} else {
			failed++
		}
	}
	return passed, failed
}

func Run(ctx context.Context, root string, list []Check, opts Options) Report {
	report := Report{Cwd: root}
	// Detection ran in the working tree. A new, uncommitted module
	// cannot be built in a clean HEAD checkout.
	missingModule := false
	if opts.Baseline {
		_, err := os.Stat(filepath.Join(root, "go.mod"))
		missingModule = os.IsNotExist(err)
	}
	for _, check := range list {
		if ctx.Err() != nil {
			report.Results = append(report.Results, Result{Name: check.Name, Kind: check.Kind, Code: -1, Error: ctx.Err().Error()})
			break
		}
		if missingModule && check.Dir == "" && check.Source == CheckSourceAuto && len(check.Argv) > 0 && check.Argv[0] == "go" {
			report.Results = append(report.Results, Result{Name: check.Name, Kind: check.Kind, Source: check.Source, Argv: check.Argv, Code: -1, Error: "no go.mod in HEAD. Go checks require the working tree's module file"})
			continue
		}
		report.Results = append(report.Results, runCheck(ctx, root, check, opts))
	}
	return report
}

func runCheck(ctx context.Context, root string, check Check, opts Options) (result Result) {
	argv := append([]string(nil), check.Argv...)
	result = Result{Dir: check.Dir, Name: check.Name, Kind: check.Kind, Source: check.Source, Argv: argv}
	dir, err := projectcheck.Directory(root, check.Dir)
	if err != nil {
		result.Code = -1
		result.Error = err.Error()
		return result
	}
	if check.Kind == CheckTest && check.Source != CheckSourceProject {
		argv = projectcheck.TestCommand(argv, opts.Env)
		result.Argv = argv
	}
	timeout := time.Duration(check.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = DefaultCheckTimeout
	}
	if opts.MaxCheckMS > 0 {
		limit := time.Duration(opts.MaxCheckMS) * time.Millisecond
		if limit > 0 && limit < timeout {
			timeout = limit
		}
	}
	plain := argv
	var coverEnv []string
	if opts.Coverage && check.Kind == CheckTest && (projectcheck.IsGoTest(argv) || check.Source != CheckSourceProject) {
		profile := filepath.Join(os.TempDir(), fmt.Sprintf("endmin-cover-%d.out", time.Now().UnixNano()))
		if covered, env := projectcheck.CoverageCommand(argv, profile); covered != nil {
			argv, coverEnv = covered, env
			result.Argv = argv
			result.Coverage = profile
		}
	}
	capBytes := opts.CapBytes
	if capBytes <= 0 {
		capBytes = DefaultCheckCap
	}
	env := opts.Env
	if check.Kind == CheckTrace {
		env = withEnv(env, []string{"GOTRACEBACK=all"})
	}
	env, checkTmp, tempErr := scratch.CheckTemp(env)
	if tempErr != nil {
		slog.Warn("checks: make a temporary directory", "error", tempErr)
	}
	defer func() {
		if closeErr := checkTmp.Close(); closeErr != nil && result.Error == "" {
			result.Error = closeErr.Error()
		}
	}()
	env = projectcheck.CommandEnv(argv, env)
	started := time.Now()
	raw, err := process.RunCommand(ctx, dir, argv, withEnv(env, coverEnv), timeout, capBytes)
	if err == nil && result.Coverage != "" && projectcheck.CoverageRefused(argv, raw.Code, raw.Stdout+"\n"+raw.Stderr) {
		argv = plain
		result.Argv, result.Coverage = argv, ""
		raw, err = process.RunCommand(ctx, dir, argv, env, timeout, capBytes)
	}
	result.ElapsedMS = time.Since(started).Milliseconds()
	if err != nil {
		result.Error = err.Error()
		result.Code = -1
		clipResult(&result)
		return result
	}
	result.Truncated = raw.Dropped
	result.Code = raw.Code
	result.TimedOut = raw.TimedOut
	if raw.ContextErr != nil && !raw.TimedOut {
		result.Error = raw.ContextErr.Error()
	}
	result.Stdout = raw.Stdout
	result.Stderr = raw.Stderr
	result.Passed = raw.Code == 0 && !raw.TimedOut && raw.ContextErr == nil
	if check.Kind == CheckTrace {
		result.Frames = projectcheck.ParseTraceFrames(raw.Stderr+"\n"+raw.Stdout, dir)
	} else if projectcheck.IsGoTest(argv) {
		result.Tests = projectcheck.ParseTests(raw.Stdout)
		result.Frames = projectcheck.ParseFrames(raw.Stdout, dir)
	} else if check.Kind == CheckTest && len(argv) > 0 {
		text := raw.Stdout + "\n" + raw.Stderr
		result.Tests = projectcheck.NativeTests(argv[0], text)
		if projectcheck.EmptySuite(argv[0], raw.Code, text) {
			result.Error = "no tests ran"
			result.Passed = false
		}
	}
	diagSource := raw.Stdout
	if check.Kind != CheckTest {
		diagSource += "\n" + raw.Stderr
	}
	result.Diags = projectcheck.ParseDiags(diagSource, dir)
	if check.Dir != "" {
		for i := range result.Diags {
			result.Diags[i].File = inProject(check.Dir, result.Diags[i].File)
		}
		for i := range result.Frames {
			result.Frames[i].File = inProject(check.Dir, result.Frames[i].File)
		}
	}
	clipResult(&result)
	return result
}

func withEnv(env, extra []string) []string {
	if len(extra) == 0 {
		return env
	}
	if env == nil {
		env = os.Environ()
	}
	return slices.Concat(env, extra)
}

func inProject(dir, file string) string {
	if filepath.IsAbs(file) {
		return file
	}
	return path.Join(dir, filepath.ToSlash(file))
}

func clipResult(result *Result) {
	if len(result.Stdout) > MaxCheckTextBytes {
		result.Stdout = spill.Clip(result.Stdout, MaxCheckTextBytes)
		result.Truncated = true
	}
	if len(result.Stderr) > MaxCheckTextBytes {
		result.Stderr = spill.Clip(result.Stderr, MaxCheckTextBytes)
		result.Truncated = true
	}
	if len(result.Tests) > MaxCheckEntries {
		// A late failure is more useful than the first 200 passing tests.
		kept := make([]TestResult, 0, MaxCheckEntries)
		for _, test := range result.Tests {
			if test.Action == "fail" {
				kept = append(kept, test)
				if len(kept) == MaxCheckEntries {
					break
				}
			}
		}
		for _, test := range result.Tests {
			if len(kept) == MaxCheckEntries {
				break
			}
			if test.Action != "fail" {
				kept = append(kept, test)
			}
		}
		result.Tests = kept
		result.Truncated = true
	}
	if len(result.Diags) > MaxCheckEntries {
		result.Diags = result.Diags[:MaxCheckEntries]
	}
	if len(result.Frames) > MaxCheckEntries {
		result.Frames = result.Frames[:MaxCheckEntries]
	}
}
