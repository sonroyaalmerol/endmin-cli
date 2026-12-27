package checks

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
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
		if missingModule && check.Source == CheckSourceAuto && len(check.Argv) > 0 && check.Argv[0] == "go" {
			report.Results = append(report.Results, Result{Name: check.Name, Kind: check.Kind, Source: check.Source, Argv: check.Argv, Code: -1, Error: "no go.mod in HEAD. Go checks require the working tree's module file"})
			continue
		}
		report.Results = append(report.Results, runCheck(ctx, root, check, opts))
	}
	return report
}

func runCheck(ctx context.Context, root string, check Check, opts Options) Result {
	argv := append([]string(nil), check.Argv...)
	result := Result{Name: check.Name, Kind: check.Kind, Source: check.Source, Argv: argv}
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
	raw, err := process.RunCommand(ctx, root, argv, env, timeout, capBytes)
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
		result.Frames = projectcheck.ParseTraceFrames(raw.Stderr+"\n"+raw.Stdout, root)
	} else if isGoTest(argv) {
		result.Tests = projectcheck.ParseTests(raw.Stdout)
		result.Frames = projectcheck.ParseFrames(raw.Stdout, root)
	}
	diagSource := raw.Stdout
	if check.Kind != CheckTest {
		diagSource += "\n" + raw.Stderr
	}
	result.Diags = projectcheck.ParseDiags(diagSource, root)
	clipResult(&result)
	return result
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

func isGoTest(argv []string) bool {
	return len(argv) >= 2 && filepath.Base(argv[0]) == "go" && argv[1] == "test"
}
