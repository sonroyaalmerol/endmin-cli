// Package verify judges what a command's run proves and guards a test with a temporary break.
package verify

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/tooldef"
)

const (
	ExitCodePrefix      = "exit code: "
	CheckFailedMark     = ": fail (exit "
	NoTestMatchedReport = "pass, but no test matched: check the run pattern"

	maxCheckFailLines = 200
	// killedByTimeout ends the report of a command that ran out of time.
	killedByTimeout = "command killed: timeout. It ran past its time limit, so this is no result. Set a higher timeoutMs, or run less at once, such as one package or one test."
)

func CommandReport(result process.RunResult) string {
	parts := make([]string, 0, 4)
	if out := strings.TrimRight(result.Stdout, "\n"); out != "" {
		parts = append(parts, out)
	}
	if errOut := strings.TrimRight(result.Stderr, "\n"); errOut != "" {
		parts = append(parts, "stderr:\n"+errOut)
	}
	if errors.Is(result.ContextErr, context.DeadlineExceeded) {
		parts = append(parts, killedByTimeout)
	} else if result.ContextErr != nil {
		parts = append(parts, "command killed: "+result.ContextErr.Error())
	}
	if result.Dropped {
		parts = append(parts, tooldef.CaptureDroppedNote)
	}
	parts = append(parts, ExitCodePrefix+strconv.Itoa(result.Code))
	return strings.Join(parts, "\n")
}

func NoTestRan(stdout string) bool {
	matched := false
	for _, line := range strings.Split(stdout, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "ok") {
			continue
		}
		if !strings.Contains(trimmed, "[no tests to run]") {
			return false
		}
		matched = true
	}
	return matched
}

// CheckReport keeps the lines that explain a failure: diagnostics, failing
// tests with their output, panics and FAIL summaries. ok and no-test-files
// lines are dropped.
func CheckReport(command string, result process.RunResult) string {
	if result.Code == 0 && result.ContextErr == nil {
		if NoTestRan(result.Stdout) {
			return command + ": " + NoTestMatchedReport
		}
		return command + ": pass"
	}
	lines := make([]string, 0, 32)
	for _, line := range strings.Split(result.Stdout+"\n"+result.Stderr, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "ok ") || strings.HasPrefix(trimmed, "ok\t") || strings.HasPrefix(trimmed, "?") || strings.HasPrefix(trimmed, "=== ") || strings.HasPrefix(trimmed, "--- PASS") || strings.HasPrefix(trimmed, "PASS") {
			continue
		}
		lines = append(lines, line)
		if len(lines) == maxCheckFailLines {
			lines = append(lines, "[more failure lines omitted]")
			break
		}
	}
	if errors.Is(result.ContextErr, context.DeadlineExceeded) {
		lines = append(lines, killedByTimeout)
	}
	return fmt.Sprintf("%s%s%d)\n%s", command, CheckFailedMark, result.Code, strings.Join(lines, "\n"))
}
