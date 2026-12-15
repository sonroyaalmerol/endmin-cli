package workflow

import (
	"context"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"os"
	"path/filepath"
	"time"
)

const (
	MaxCheckEntries     = 200
	MaxCheckTextBytes   = 32 << 10
	DefaultCheckCap     = 4 << 20
	DefaultCheckTimeout = 10 * time.Minute
)

type CheckOpts struct {
	MaxCheckMS int
	Coverage   bool
	Env        []string
	CapBytes   int
}

type CheckResult struct {
	Name      string       `json:"name"`
	Kind      string       `json:"kind"`
	Source    string       `json:"source,omitempty"`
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

type CheckReport struct {
	Cwd     string        `json:"cwd,omitempty"`
	Results []CheckResult `json:"results"`
}

func (r CheckReport) Passed() bool {
	for _, result := range r.Results {
		if !result.Passed {
			return false
		}
	}
	return true
}

func (r CheckReport) Failed() []string {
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

func ReportNames(report CheckReport) []string {
	names := make([]string, 0, len(report.Results))
	for _, result := range report.Results {
		names = append(names, result.Name)
	}
	return names
}

func (r CheckReport) Counts() (passed, failed int) {
	for _, result := range r.Results {
		if result.Passed {
			passed++
		} else {
			failed++
		}
	}
	return passed, failed
}

func RunChecks(ctx context.Context, root string, list []Check, opts CheckOpts) CheckReport {
	report := CheckReport{Cwd: root}
	for _, check := range list {
		report.Results = append(report.Results, runCheck(ctx, root, check, opts))
	}
	return report
}

func runCheck(ctx context.Context, root string, check Check, opts CheckOpts) CheckResult {
	argv := append([]string(nil), check.Argv...)
	result := CheckResult{Name: check.Name, Kind: check.Kind, Source: check.Source, Argv: argv}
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
	if opts.Coverage && check.Kind == CheckTest && isGoTest(argv) {
		profile := filepath.Join(os.TempDir(), fmt.Sprintf("endmin-cover-%d.out", time.Now().UnixNano()))
		argv = append(argv, "-covermode=atomic", "-coverprofile="+profile)
		result.Argv = argv
		result.Coverage = profile
	}
	capBytes := opts.CapBytes
	if capBytes <= 0 {
		capBytes = DefaultCheckCap
	}
	env := opts.Env
	if check.Kind == CheckTrace {
		if env == nil {
			env = append([]string{}, os.Environ()...)
		} else {
			env = append([]string{}, env...)
		}
		env = append(env, "GOTRACEBACK=all")
	}
	started := time.Now()
	raw, err := base.RunCommand(ctx, root, argv, env, timeout, capBytes)
	result.ElapsedMS = time.Since(started).Milliseconds()
	if err != nil {
		result.Error = err.Error()
		result.Code = -1
		clipResult(&result)
		return result
	}
	result.Code = raw.Code
	result.TimedOut = raw.TimedOut
	if raw.ContextErr != nil && !raw.TimedOut {
		result.Error = raw.ContextErr.Error()
	}
	result.Stdout = raw.Stdout
	result.Stderr = raw.Stderr
	result.Passed = raw.Code == 0 && !raw.TimedOut && raw.ContextErr == nil
	if check.Kind == CheckTrace {
		result.Frames = ParseTraceFrames(raw.Stderr+"\n"+raw.Stdout, root)
	} else if isGoTest(argv) {
		result.Tests = ParseTests(raw.Stdout)
		result.Frames = ParseFrames(raw.Stdout, root)
	}
	diagSource := raw.Stdout
	if check.Kind != CheckTest {
		diagSource += "\n" + raw.Stderr
	}
	result.Diags = ParseDiags(diagSource, root)
	clipResult(&result)
	return result
}

func clipResult(result *CheckResult) {
	if len(result.Stdout) > MaxCheckTextBytes {
		result.Stdout = result.Stdout[:MaxCheckTextBytes] + "\n[output truncated]"
		result.Truncated = true
	}
	if len(result.Stderr) > MaxCheckTextBytes {
		result.Stderr = result.Stderr[:MaxCheckTextBytes] + "\n[output truncated]"
		result.Truncated = true
	}
	if len(result.Tests) > MaxCheckEntries {
		result.Tests = result.Tests[:MaxCheckEntries]
	}
	if len(result.Diags) > MaxCheckEntries {
		result.Diags = result.Diags[:MaxCheckEntries]
	}
	if len(result.Frames) > MaxCheckEntries {
		result.Frames = result.Frames[:MaxCheckEntries]
	}
}

func isGoTest(argv []string) bool {
	return len(argv) >= 2 && filepath.Base(argv[0]) == "go" && argv[1] == "test"
}
