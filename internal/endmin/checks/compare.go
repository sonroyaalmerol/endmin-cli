package checks

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/procexec"
)

const (
	DeltaNew       = "new"
	DeltaExisting  = "pre-existing"
	rerunCap       = 8
	rerunTimeoutMS = 300000
)

type Failure struct {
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
		if !ok || failure.Name == "" || result.Kind != KindTest || !isGoTest(result.Argv) || confirmed >= rerunCap {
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

func rerunPasses(ctx context.Context, root string, env []string, result Result, name string) bool {
	argv := append([]string(nil), result.Argv...)
	argv = append(argv, "-run", "^"+regexp.QuoteMeta(name)+"$")
	timeout := time.Duration(rerunTimeoutMS) * time.Millisecond
	raw, err := procexec.Run(ctx, root, argv, env, timeout, DefaultCheckCap)
	if err != nil {
		return false
	}
	return raw.Code == 0 && !raw.TimedOut && raw.ContextErr == nil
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

var ErrNoBaseline = errors.New("checks: no baseline report")
