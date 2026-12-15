package workflow

import (
	"context"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	DeltaNew       = "new"
	DeltaExisting  = "pre-existing"
	rerunCap       = 8
	rerunTimeoutMS = 300000
)

type CheckFailure struct {
	Key   string `json:"key"`
	Check string `json:"check"`
	Name  string `json:"name,omitempty"`
	File  string `json:"file,omitempty"`
	Line  int    `json:"line,omitempty"`
	Msg   string `json:"msg,omitempty"`
}

type CheckDelta struct {
	New         []CheckFailure `json:"new,omitempty"`
	PreExisting []CheckFailure `json:"preExisting,omitempty"`
	Unknown     []CheckFailure `json:"unknown,omitempty"`
	Fixed       []CheckFailure `json:"fixed,omitempty"`
	Flaky       []string       `json:"flaky,omitempty"`
}

func CompareChecks(baseline, current CheckReport) CheckDelta {
	before := failures(baseline)
	executed := executedKeys(baseline)
	after := failures(current)
	delta := CheckDelta{}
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

func sortFailures(list []CheckFailure, report CheckReport) {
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

func ConfirmFlaky(ctx context.Context, root string, env []string, delta CheckDelta, current CheckReport) CheckDelta {
	if len(delta.New) == 0 {
		return delta
	}
	checksBy := make(map[string]CheckResult, len(current.Results))
	for _, result := range current.Results {
		checksBy[result.Name] = result
	}
	remaining := make([]CheckFailure, 0, len(delta.New))
	confirmed := 0
	for _, failure := range delta.New {
		result, ok := checksBy[failure.Check]
		if !ok || failure.Name == "" || result.Kind != CheckTest || !isGoTest(result.Argv) || confirmed >= rerunCap {
			remaining = append(remaining, failure)
			continue
		}
		confirmed++
		if rerunPasses(ctx, root, env, result, failure.Name) {
			delta.Flaky = append(delta.Flaky, failure.Name)
			continue
		}
		remaining = append(remaining, failure)
	}
	delta.New = remaining
	return delta
}

func rerunPasses(ctx context.Context, root string, env []string, result CheckResult, name string) bool {
	argv := append([]string(nil), result.Argv...)
	argv = append(argv, "-run", "^"+regexp.QuoteMeta(name)+"$")
	timeout := time.Duration(rerunTimeoutMS) * time.Millisecond
	raw, err := base.RunCommand(ctx, root, argv, env, timeout, DefaultCheckCap)
	if err != nil {
		return false
	}
	return raw.Code == 0 && !raw.TimedOut && raw.ContextErr == nil
}

func executedKeys(report CheckReport) map[string]bool {
	out := make(map[string]bool)
	for _, result := range report.Results {
		out[result.Name] = true
		for _, test := range result.Tests {
			out[result.Name+"/"+test.Pkg+"/"+test.Name] = true
		}
	}
	return out
}

func ranInBaseline(executed map[string]bool, failure CheckFailure) bool {
	if failure.Name != "" {
		return executed[failure.Key]
	}
	return executed[failure.Check]
}

func failures(report CheckReport) map[string]CheckFailure {
	out := make(map[string]CheckFailure)
	for _, result := range report.Results {
		if result.Passed {
			continue
		}
		local := make([]CheckFailure, 0, len(result.Tests)+len(result.Diags))
		for _, test := range result.Tests {
			if test.Action != "fail" {
				continue
			}
			local = append(local, CheckFailure{
				Key:   result.Name + "/" + test.Pkg + "/" + test.Name,
				Check: result.Name,
				Name:  test.Name,
				Msg:   firstLine(test.Output),
			})
		}
		for _, diag := range result.Diags {
			local = append(local, CheckFailure{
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
			local = append(local, CheckFailure{Key: result.Name, Check: result.Name, Msg: message})
		}
		for _, failure := range local {
			out[failure.Key] = failure
		}
	}
	return out
}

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

func (d CheckDelta) Summary() string {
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

func DescribeFailure(failure CheckFailure) string {
	if failure.Name != "" {
		return failure.Check + "/" + failure.Name
	}
	if failure.File != "" {
		return failure.Check + "/" + failure.File + ":" + strconv.Itoa(failure.Line) + " " + failure.Msg
	}
	return failure.Check + " " + failure.Msg
}
