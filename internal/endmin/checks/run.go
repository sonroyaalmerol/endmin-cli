package checks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/procexec"
)

const (
	MaxEntries      = 200
	MaxTextBytes    = 32 << 10
	DefaultCheckCap = 4 << 20
	DefaultTimeout  = 10 * time.Minute
)

type Opts struct {
	MaxCheckMS int
	Coverage   bool
	Env        []string
	CapBytes   int
}

type Result struct {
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

type Report struct {
	Cwd     string   `json:"cwd,omitempty"`
	Results []Result `json:"results"`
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

func Run(ctx context.Context, root string, list []Check, opts Opts) Report {
	report := Report{Cwd: root}
	for _, check := range list {
		report.Results = append(report.Results, runCheck(ctx, root, check, opts))
	}
	return report
}

func runCheck(ctx context.Context, root string, check Check, opts Opts) Result {
	argv := append([]string(nil), check.Argv...)
	result := Result{Name: check.Name, Kind: check.Kind, Source: check.Source, Argv: argv}
	timeout := time.Duration(check.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if opts.MaxCheckMS > 0 {
		limit := time.Duration(opts.MaxCheckMS) * time.Millisecond
		if limit > 0 && limit < timeout {
			timeout = limit
		}
	}
	if opts.Coverage && check.Kind == KindTest && isGoTest(argv) {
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
	if check.Kind == KindTrace {
		if env == nil {
			env = append([]string{}, os.Environ()...)
		} else {
			env = append([]string{}, env...)
		}
		env = append(env, "GOTRACEBACK=all")
	}
	started := time.Now()
	raw, err := procexec.Run(ctx, root, argv, env, timeout, capBytes)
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
	if check.Kind == KindTrace {
		result.Frames = ParseTraceFrames(raw.Stderr+"\n"+raw.Stdout, root)
	} else if isGoTest(argv) {
		result.Tests = ParseTests(raw.Stdout)
		result.Frames = ParseFrames(raw.Stdout, root)
	}
	diagSource := raw.Stdout
	if check.Kind != KindTest {
		diagSource += "\n" + raw.Stderr
	}
	result.Diags = ParseDiags(diagSource, root)
	clipResult(&result)
	return result
}

func clipResult(result *Result) {
	if len(result.Stdout) > MaxTextBytes {
		result.Stdout = result.Stdout[:MaxTextBytes] + "\n[output truncated]"
		result.Truncated = true
	}
	if len(result.Stderr) > MaxTextBytes {
		result.Stderr = result.Stderr[:MaxTextBytes] + "\n[output truncated]"
		result.Truncated = true
	}
	if len(result.Tests) > MaxEntries {
		result.Tests = result.Tests[:MaxEntries]
	}
	if len(result.Diags) > MaxEntries {
		result.Diags = result.Diags[:MaxEntries]
	}
	if len(result.Frames) > MaxEntries {
		result.Frames = result.Frames[:MaxEntries]
	}
}

func isGoTest(argv []string) bool {
	return len(argv) >= 2 && filepath.Base(argv[0]) == "go" && argv[1] == "test"
}

func Summary(report Report) string {
	passed, failed := report.Counts()
	lines := []string{fmt.Sprintf("checks=%d passed=%d failed=%d", len(report.Results), passed, failed)}
	for _, result := range report.Results {
		status := "pass"
		if !result.Passed {
			status = "fail"
		}
		if result.TimedOut {
			status = "timeout"
		} else if result.Error != "" && result.Code < 0 {
			status = "error"
		}
		lines = append(lines, fmt.Sprintf("%s %s %dms %s", status, result.Name, result.ElapsedMS, strings.Join(result.Argv, " ")))
		for _, test := range result.Tests {
			if test.Action != "fail" {
				continue
			}
			lines = append(lines, "  test "+test.Name)
		}
		for _, diag := range result.Diags {
			lines = append(lines, fmt.Sprintf("  %s:%d %s", diag.File, diag.Line, diag.Msg))
		}
		for _, frame := range result.Frames {
			lines = append(lines, fmt.Sprintf("  frame %s:%d", frame.File, frame.Line))
		}
		if result.Error != "" {
			lines = append(lines, "  error "+result.Error)
		}
	}
	return strings.Join(lines, "\n")
}

var ErrNoChecks = errors.New("checks: nothing to run")
